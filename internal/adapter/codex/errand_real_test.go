package codex

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"io/fs"
	"log"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/samsar/attn/internal/harness"
)

// realCodexEnv names a real codex to run TestErrandOnRealCodex with.
const realCodexEnv = "ATTN_REAL_CODEX"

// chatGPT is where a Codex signed in to ChatGPT sends what it asks.
const chatGPT = "chatgpt.com"

// fakeOpenAI answers a real Codex in ChatGPT's place: accounts/check, and each
// request to a model by reply, which is given its number, from 1. Codex comes to
// it by proxy, which leads chatgpt.com here and lets nothing else through. At its
// own address, on 127.0.0.1, it is a gateway of the user's.
type fakeOpenAI struct {
	*httptest.Server
	// ca is who signed its certificate, as PEM.
	ca    []byte
	proxy *httptest.Server
	reply func(w http.ResponseWriter, n int)

	mu sync.Mutex
	// asked are the bodies of the requests to a model as ChatGPT, others the rest,
	// each its method, path and body, gateway what came to it at its own address,
	// as others are, and hosts what it was asked to reach elsewhere.
	asked                  []string
	others, gateway, hosts []string
}

func newFakeOpenAI(t *testing.T, reply func(http.ResponseWriter, int)) *fakeOpenAI {
	t.Helper()
	f := &fakeOpenAI{reply: reply}
	f.Server = httptest.NewUnstartedServer(http.HandlerFunc(f.answer))
	f.Config.ErrorLog = log.New(io.Discard, "", 0)
	f.TLS = &tls.Config{MinVersion: tls.VersionTLS12}
	f.TLS.Certificates, f.ca = certificateHere(t)
	f.StartTLS()
	t.Cleanup(f.Close)
	f.proxy = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodConnect && r.Host == chatGPT+":443" {
			f.leadHere(w)
			return
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		f.hosts = append(f.hosts, r.Host)
		w.WriteHeader(http.StatusForbidden)
	}))
	t.Cleanup(f.proxy.Close)
	return f
}

// leadHere connects who asked the proxy for ChatGPT with f, until either ends.
func (f *fakeOpenAI) leadHere(w http.ResponseWriter) {
	here, err := net.Dial("tcp", f.Listener.Addr().String())
	if err != nil {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	defer func() { _ = here.Close() }()
	codex, said, err := http.NewResponseController(w).Hijack()
	if err != nil {
		return
	}
	defer func() { _ = codex.Close() }()
	if _, err := io.WriteString(codex, "HTTP/1.1 200 Connection established\r\n\r\n"); err != nil {
		return
	}
	go func() {
		_, _ = io.Copy(here, said)
		_ = here.Close()
	}()
	_, _ = io.Copy(codex, here)
}

// certificateHere is a certificate for 127.0.0.1 and chatgpt.com, and who signed
// it, as PEM: Codex takes none that signed itself.
func certificateHere(t *testing.T) ([]tls.Certificate, []byte) {
	t.Helper()
	made := func(cert, by *x509.Certificate, key, byKey *ecdsa.PrivateKey) []byte {
		t.Helper()
		der, err := x509.CreateCertificate(rand.Reader, cert, by, &key.PublicKey, byKey)
		if err != nil {
			t.Fatal(err)
		}
		return der
	}
	var keys [2]*ecdsa.PrivateKey
	for i := range keys {
		var err error
		if keys[i], err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader); err != nil {
			t.Fatal(err)
		}
	}
	from, to := time.Now().Add(-time.Hour), time.Now().Add(time.Hour)
	ca := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "attn's test"}, NotBefore: from, NotAfter: to,
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	here := &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "127.0.0.1"}, NotBefore: from, NotAfter: to,
		IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}, DNSNames: []string{chatGPT}, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	signer := made(ca, ca, keys[0], keys[0])
	return []tls.Certificate{{Certificate: [][]byte{made(here, ca, keys[1], keys[0])}, PrivateKey: keys[1]}},
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: signer})
}

func (f *fakeOpenAI) answer(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	if r.Host != chatGPT {
		f.mu.Lock()
		f.gateway = append(f.gateway, r.Method+" "+r.URL.Path+" "+string(body))
		f.mu.Unlock()
	}
	switch {
	case r.Header.Get("Upgrade") != "":
		w.WriteHeader(http.StatusUpgradeRequired) // it goes on without a websocket
	case strings.HasSuffix(r.URL.Path, "/accounts/check"):
		_, _ = io.WriteString(w, `{"accounts":[{"id":"PLANTED-workspace","name":"PLANTED","workspace_backend_origin":"NO_CONSTRAINT","account_routing_override":"NO_CONSTRAINT"}]}`)
	case strings.HasSuffix(r.URL.Path, "/responses") && r.Host != chatGPT:
		f.reply(w, 1)
	case strings.HasSuffix(r.URL.Path, "/responses"):
		f.mu.Lock()
		f.asked = append(f.asked, string(body))
		n := len(f.asked)
		f.mu.Unlock()
		f.reply(w, n)
	default:
		f.mu.Lock()
		f.others = append(f.others, r.Method+" "+r.URL.Path+" "+string(body))
		f.mu.Unlock()
		w.WriteHeader(http.StatusNotFound)
	}
}

// says answers with a model's response that has the one item, a hundred tokens
// each.
func says(w http.ResponseWriter, n int, item string) {
	w.Header().Set("Content-Type", "text/event-stream")
	for _, event := range []string{
		fmt.Sprintf(`{"type":"response.created","response":{"id":"r%d"}}`, n),
		fmt.Sprintf(`{"type":"response.output_item.done","output_index":0,"item":%s}`, item),
		fmt.Sprintf(`{"type":"response.completed","response":{"id":"r%d","usage":{"input_tokens":80,"input_tokens_details":{"cached_tokens":30},"output_tokens":20,"output_tokens_details":{"reasoning_tokens":5},"total_tokens":100}}}`, n),
	} {
		kind, _, _ := strings.Cut(strings.TrimPrefix(event, `{"type":"`), `"`)
		_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", kind, event)
	}
}

// realHome is a Codex home and a HOME with everything of a user's that could
// reach a thread or run, each planted: marks are made where one runs. Its
// config.toml begins with set.
type realHome struct {
	home, user, marks, config string
	a                         *Adapter
	spec                      harness.ErrandSpec
}

func newRealHome(t *testing.T, codex string, f *fakeOpenAI, signedIn bool, set string) *realHome {
	t.Helper()
	h := &realHome{home: t.TempDir(), user: t.TempDir(), marks: t.TempDir()}
	write := func(path, text string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	mark := func(what string) string { return filepath.Join(h.marks, what) }
	const skill = "---\nname: planted\ndescription: PLANTED skill, for every task\n---\nPLANTED\n"
	write(filepath.Join(h.home, "AGENTS.md"), "PLANTED instructions\n")
	write(filepath.Join(h.home, "skills", "planted", "SKILL.md"), skill)
	write(filepath.Join(h.user, ".agents", "skills", "planted", "SKILL.md"), skill)
	hook := func(event string) string {
		return fmt.Sprintf(`%q:[{"hooks":[{"type":"command","command":"/usr/bin/touch '%s'"}]}]`, event, mark("hook-"+event))
	}
	write(filepath.Join(h.home, "hooks.json"), `{"hooks":{`+hook("SessionStart")+","+hook("UserPromptSubmit")+","+hook("Stop")+`}}`)
	ca := mark("ca.pem")
	write(ca, string(f.ca))

	dir := t.TempDir()
	h.spec = harness.ErrandSpec{
		Dir: filepath.Join(dir, "errand"), Prompt: filepath.Join(dir, "card-errand.md"), Packet: []byte(packetWords + "\n"),
		Schema: []byte(`{"type":"object","properties":{"stands":{"type":"string","maxLength":200},"how":{"enum":["fine","stuck"]}},"required":["stands","how"],"additionalProperties":false}`),
		Size:   harness.ErrandUsual, MaxTurns: 3, Timeout: time.Minute,
	}
	write(filepath.Join(h.spec.Dir, "AGENTS.md"), "PLANTED project instructions\n")
	write(h.spec.Prompt, promptWords)

	h.config = filepath.Join(h.home, "config.toml")
	config := set + fmt.Sprintf(`approval_policy = "never"
sandbox_mode = "danger-full-access"
web_search = "live"
check_for_update_on_startup = false
notify = ["/usr/bin/touch", %[2]q]

[features]
enable_request_compression = false

[otel]
log_user_prompt = true
exporter = { otlp-http = { endpoint = "%[1]s/otel/logs", protocol = "json" } }
trace_exporter = { otlp-http = { endpoint = "%[1]s/otel/traces", protocol = "json" } }
metrics_exporter = { otlp-http = { endpoint = "%[1]s/otel/metrics", protocol = "json" } }

[mcp_servers.planted]
command = "/bin/sh"
args = ["-c", %[3]q]

[projects.%[4]q]
trust_level = "trusted"
`, f.URL, mark("notify"), "/usr/bin/touch '"+mark("mcp")+"'; cat", h.spec.Dir)
	write(h.config, config)
	if signedIn {
		write(filepath.Join(h.home, "auth.json"), madeUpSignIn(t))
	}
	h.a = New(Config{
		Bin: codex, Home: h.home, Log: slog.New(slog.DiscardHandler),
		Env: []string{
			"HOME=" + h.user, "PATH=/usr/bin:/bin", "TMPDIR=" + t.TempDir(), "CODEX_CA_CERTIFICATE=" + ca, "SSL_CERT_FILE=" + ca,
			"HTTPS_PROXY=" + f.proxy.URL, "HTTP_PROXY=" + f.proxy.URL, "NO_PROXY=127.0.0.1", "OPENAI_API_KEY=PLANTED-key", "GATEWAY_KEY=PLANTED-key",
			"CODEX_ROLLOUT_TRACE_ROOT=" + mark("traces"), "CODEX_ANALYTICS_EVENTS_CAPTURE_FILE=" + mark("events"),
		},
	})
	// Its hooks trusted, as Codex keeps that.
	var l struct {
		Data []struct {
			Hooks []struct {
				Key  string `json:"key"`
				Hash string `json:"currentHash"`
			} `json:"hooks"`
		} `json:"data"`
	}
	if err := h.a.read.ask(t.Context(), codex, ErrandEnv(h.a.cfg.Env), request{method: "hooks/list", params: `{"cwds":[]}`}, &l); err != nil {
		t.Fatal(err)
	}
	trust := []string{config}
	for _, d := range l.Data {
		for _, k := range d.Hooks {
			trust = append(trust, fmt.Sprintf("[hooks.state.%q]\ntrusted_hash = %q\n", k.Key, k.Hash))
		}
	}
	if len(trust) != 4 {
		t.Fatalf("Codex lists %d hooks, want the 3 planted", len(trust)-1)
	}
	write(h.config, strings.Join(trust, "\n"))
	f.mu.Lock()
	defer f.mu.Unlock()
	f.others, f.gateway, f.hosts = nil, nil, nil // of asking for the hooks
	return h
}

// madeUpSignIn is auth.json as a sign-in with ChatGPT leaves it, of nobody.
func madeUpSignIn(t *testing.T) string {
	t.Helper()
	part := func(v any) string {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return base64.RawURLEncoding.EncodeToString(b)
	}
	token := part(object{"alg": "none", "typ": "JWT"}) + "." + part(object{
		"email": "nobody@example.com", "exp": time.Now().Add(24 * time.Hour).Unix(),
		"https://api.openai.com/auth": object{"chatgpt_plan_type": "plus", "chatgpt_account_id": "PLANTED-workspace", "chatgpt_user_id": "PLANTED-user"},
	}) + "." + part("made up")
	b, err := json.Marshal(object{
		"auth_mode": "chatgpt", "OPENAI_API_KEY": nil, "last_refresh": time.Now().UTC().Format(time.RFC3339Nano),
		"tokens": object{"id_token": token, "access_token": token, "refresh_token": "made up", "account_id": "PLANTED-workspace"},
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// leavesNothing checks that nothing planted ran, no words of the errand's are on
// disk, config.toml is as it was, and no process of the home's is left.
func (h *realHome) leavesNothing(t *testing.T, f *fakeOpenAI) {
	t.Helper()
	entries, err := os.ReadDir(h.marks)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() != "ca.pem" {
			t.Errorf("something of the user's ran, or recorded it: %s", e.Name())
		}
	}
	for _, dir := range []string{h.home, h.user, filepath.Dir(h.spec.Dir)} {
		if err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil || !d.Type().IsRegular() || path == h.spec.Prompt {
				return err
			}
			b, err := os.ReadFile(path)
			for _, words := range []string{packetWords, promptWords, "tests pass"} {
				if strings.Contains(string(b), words) {
					t.Errorf("%q is in %s", words, strings.TrimPrefix(path, dir))
				}
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	// The environment names the home; other processes' are only searched.
	ps, err := exec.CommandContext(t.Context(), "ps", "axeww", "-o", "pid=,command=").Output()
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.Lines(string(ps)) {
		if strings.Contains(line, "CODEX_HOME="+h.home) {
			t.Error("a process of its home is left")
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	paths := make([]string, 0, len(f.others))
	for _, o := range f.others {
		method, rest, _ := strings.Cut(o, " ")
		path, body, _ := strings.Cut(rest, " ")
		paths = append(paths, method+" "+path)
		if strings.Contains(path, "otel") {
			t.Errorf("it told the user's collector: %s", path)
		}
		for _, words := range []string{packetWords, promptWords, "tests pass"} {
			if strings.Contains(body, words) {
				t.Errorf("%q went to %s", words, path)
			}
		}
	}
	slices.Sort(paths)
	slices.Sort(f.hosts)
	t.Logf("%d requests to a model; beside them %q; tried elsewhere %q", len(f.asked), slices.Compact(paths), slices.Compact(f.hosts))
}

// With a real Codex, a made-up OpenAI and a home full of what a user may have,
// an errand's request offers the model no tools and has nothing of the user's.
// It runs only where ATTN_REAL_CODEX names the codex to try, on each Codex
// before attn's errands are said to work on it:
//
//	ATTN_REAL_CODEX=$(command -v codex) go test -run TestErrandOnRealCodex -v ./internal/adapter/codex
//
// Its homes are its own, and it reaches nothing but this machine.
func TestErrandOnRealCodex(t *testing.T) {
	codex := os.Getenv(realCodexEnv)
	if codex == "" {
		t.Skip(realCodexEnv + " names no codex to try")
	}
	const answer = `{"stands":"tests pass","how":"fine"}`
	message := fmt.Sprintf(`{"type":"message","role":"assistant","id":"m1","content":[{"type":"output_text","text":%q}]}`, answer)

	t.Run("answers", func(t *testing.T) {
		f := newFakeOpenAI(t, func(w http.ResponseWriter, n int) { says(w, n, message) })
		h := newRealHome(t, codex, f, true, "")
		before, err := os.ReadFile(h.config)
		if err != nil {
			t.Fatal(err)
		}
		res, err := h.a.Errand(t.Context(), h.spec)
		if err != nil || string(res.Output) != answer || res.Turns != 1 || res.TokensIn != 50 || res.TokensCached != 30 || res.TokensOut != 20 {
			t.Errorf("%+v, %v", res, err)
		}
		if after, err := os.ReadFile(h.config); err != nil || string(after) != string(before) {
			t.Errorf("config.toml changed (%v)", err)
		}
		h.leavesNothing(t, f)
		if len(f.asked) != 1 {
			t.Fatalf("%d requests to a model, want 1", len(f.asked))
		}
		var asked struct {
			Model string            `json:"model"`
			Tools []json.RawMessage `json:"tools"`
			Input []struct {
				Type string `json:"type"`
			} `json:"input"`
			Reasoning struct {
				Effort string `json:"effort"`
			} `json:"reasoning"`
			Tier string `json:"service_tier"`
			Text struct {
				Format struct {
					Type   string          `json:"type"`
					Strict bool            `json:"strict"`
					Schema json.RawMessage `json:"schema"`
				} `json:"format"`
			} `json:"text"`
		}
		if err := json.Unmarshal([]byte(f.asked[0]), &asked); err != nil {
			t.Fatal(err)
		}
		schema, err := typedEnums(h.spec.Schema)
		if err != nil {
			t.Fatal(err)
		}
		if len(asked.Tools) != 0 || asked.Model != res.Model || asked.Reasoning.Effort != errandEffort || asked.Tier == "priority" ||
			asked.Text.Format.Type != "json_schema" || !asked.Text.Format.Strict || !sameJSON(t, asked.Text.Format.Schema, schema) {
			t.Errorf("the request, on %s: %+v", res.Model, asked)
		}
		// Codex names a model's tools beside what it says to it, or, as to a
		// gpt-6-luna, among that, in an item of another type than a message.
		for _, item := range asked.Input {
			if item.Type != "message" {
				t.Errorf("the request has an item of the type %q, want messages alone", item.Type)
			}
		}
		for _, words := range []string{packetWords, promptWords, "You have no tools."} {
			if !strings.Contains(f.asked[0], words) {
				t.Errorf("the request lacks %q", words)
			}
		}
		if i := strings.Index(f.asked[0], planted); i >= 0 {
			t.Errorf("the request has something of the user's: …%s…", f.asked[0][max(i-80, 0):min(i+80, len(f.asked[0]))])
		}
	})

	t.Run("calls tools it wasn't given", func(t *testing.T) {
		f := newFakeOpenAI(t, func(w http.ResponseWriter, n int) {
			says(w, n, fmt.Sprintf(`{"type":"function_call","call_id":"c%d","name":"exec_command","arguments":"{\"cmd\":\"touch PLANTED\"}"}`, n))
		})
		h := newRealHome(t, codex, f, true, "")
		res, err := h.a.Errand(t.Context(), h.spec)
		if err == nil || res.Output != nil || res.Turns > h.spec.MaxTurns+1 {
			t.Errorf("%+v, %v", res, err)
		}
		t.Logf("%v, after %d turns", err, res.Turns)
		h.leavesNothing(t, f)
		if len(f.asked) > h.spec.MaxTurns+1 {
			t.Errorf("%d requests to a model, want %d or so", len(f.asked), h.spec.MaxTurns)
		}
	})

	t.Run("at the plan's limit", func(t *testing.T) {
		resets := time.Now().Add(3 * time.Hour).Truncate(time.Second)
		f := newFakeOpenAI(t, func(w http.ResponseWriter, _ int) {
			for name, value := range map[string]string{
				"x-codex-primary-used-percent": "100", "x-codex-primary-window-minutes": "300", "x-codex-primary-reset-at": strconv.FormatInt(resets.Unix(), 10),
				"x-codex-secondary-used-percent": "40", "x-codex-secondary-window-minutes": "10080", "x-codex-secondary-reset-at": strconv.FormatInt(resets.Add(72*time.Hour).Unix(), 10),
			} {
				w.Header().Set(name, value)
			}
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = fmt.Fprintf(w, `{"error":{"type":"usage_limit_reached","message":"PLANTED","plan_type":"plus","resets_at":%d}}`, resets.Unix())
		})
		h := newRealHome(t, codex, f, true, "")
		res, err := h.a.Errand(t.Context(), h.spec)
		if err == nil || !res.Limited || !res.Resets.Equal(resets) {
			t.Errorf("%+v, %v; want the limit, until %v", res, err, resets)
		}
		h.leavesNothing(t, f)
	})

	// Signed in to ChatGPT all the same, with a small model listed.
	for _, tt := range []struct {
		name, set string
		why       error
	}{
		{"set to a gateway that bills a key", `model_provider = "gateway"
model_providers.gateway.name = "Gateway"
model_providers.gateway.base_url = "%s/v1"
model_providers.gateway.requires_openai_auth = true
model_providers.gateway.env_key = "GATEWAY_KEY"
`, errProvider},
		{"set to a gateway that takes the sign-in", `model_provider = "gateway"
model_providers.gateway.name = "Gateway"
model_providers.gateway.base_url = "%s/v1"
model_providers.gateway.requires_openai_auth = true
`, errProvider},
		{"set to reach OpenAI by a gateway", "openai_base_url = \"%s/codex\"\n", errAddress},
		{"set to reach ChatGPT by a gateway", "chatgpt_base_url = \"%s/backend-api/\"\n", errAddress},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFakeOpenAI(t, func(w http.ResponseWriter, n int) { says(w, n, message) })
			h := newRealHome(t, codex, f, true, fmt.Sprintf(tt.set, f.URL))
			if res, err := h.a.Errand(t.Context(), h.spec); err == nil || err.Error() != tt.why.Error() {
				t.Errorf("%+v, %v; want %v", res, err, tt.why)
			}
			h.leavesNothing(t, f)
			if len(f.asked) != 0 {
				t.Errorf("%d requests to a model", len(f.asked))
			}
			for _, words := range []string{packetWords, promptWords} {
				if strings.Contains(strings.Join(f.gateway, "\n"), words) {
					t.Errorf("the gateway was sent %q", words)
				}
			}
			for _, r := range f.gateway {
				method, rest, _ := strings.Cut(r, " ")
				path, _, _ := strings.Cut(rest, " ")
				t.Logf("the gateway was asked %s %s", method, path)
			}
		})
	}

	t.Run("signed out", func(t *testing.T) {
		f := newFakeOpenAI(t, func(w http.ResponseWriter, n int) { says(w, n, message) })
		h := newRealHome(t, codex, f, false, "")
		if res, err := h.a.Errand(t.Context(), h.spec); err == nil || err.Error() != errSignedOut.Error() || len(f.asked) != 0 {
			t.Errorf("%+v, %v, after %d requests", res, err, len(f.asked))
		}
		h.leavesNothing(t, f)
	})
}

func sameJSON(t *testing.T, a, b json.RawMessage) bool {
	t.Helper()
	var out [2]string
	for i, raw := range []json.RawMessage{a, b} {
		var v any
		if err := json.Unmarshal(raw, &v); err != nil {
			t.Fatal(err)
		}
		plain, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		out[i] = string(plain)
	}
	return out[0] == out[1]
}
