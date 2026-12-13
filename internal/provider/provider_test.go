package provider_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/config"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/provider"
	"github.com/samsar/attn/internal/provider/providertest"
)

// hosts are an ssh host, an exec host and a host of a provider.
var hosts = []config.Host{
	{Name: "vm", SSH: "dev@vm.example"},
	{Name: "lab", Exec: []string{"/usr/local/bin/docker", "exec", "-i", "attn-lab", "attn", "node", "dial-stdio"}},
	{Name: "sb", Provider: "fake", Machine: "m1", SSH: "dev@sb.example", Idle: config.Idle{Policy: config.IdleKeep}},
}

// fake is a provider that can start and stop its two machines, reached by
// ssh and by a command.
func fake() *providertest.Fake {
	return &providertest.Fake{
		About: provider.Info{Name: "fake", Version: "1.0", Capabilities: []provider.Verb{provider.VerbStart, provider.VerbStop},
			Facts: provider.Facts{StopKeeps: "disk", SleepsAfter: 30 * time.Second, AwakeWhile: []string{"stream"}}},
		Machines: []provider.Machine{
			{ID: "m1", Name: "one", State: model.MachineRunning, For: time.Hour, Location: "fake (lon)", Ours: true},
			{ID: "m2", Name: "two", State: model.MachineAsleep, Left: 2 * time.Hour},
		},
		Reaches: map[string]provider.Reach{
			"m1": {SSH: &provider.SSHReach{Destination: "dev@m1.example"}},
			"m2": {Exec: &provider.ExecReach{Dial: []string{"/usr/local/bin/fake", "exec", "m2", "--", "attn", "node", "dial-stdio"}}},
		},
	}
}

func TestStaticContract(t *testing.T) { providertest.Contract(t, provider.NewStatic(hosts)) }

func TestFakeContract(t *testing.T) { providertest.Contract(t, fake()) }

// The static provider says it is static, with no lifecycle; lists each ssh:
// and exec: host by its name, unknown; reaches each as config.yaml gives
// it; and answers any other machine not-found and every lifecycle verb
// unsupported.
func TestStatic(t *testing.T) {
	ctx := t.Context()
	p := provider.NewStatic(hosts)
	if info, err := p.Info(ctx); err != nil || info.Name != "static" || info.Capabilities != nil || !isZero(info.Facts) {
		t.Errorf("Info %+v, %v", info, err)
	}
	machines, err := p.List(ctx)
	want := []provider.Machine{{ID: "vm", Name: "vm", State: model.MachineUnknown}, {ID: "lab", Name: "lab", State: model.MachineUnknown}}
	if err != nil || !slices.Equal(machines, want) {
		t.Errorf("List %+v, %v", machines, err)
	}
	if r, err := p.Reach(ctx, "vm"); err != nil || r.Exec != nil || r.SSH.Destination != "dev@vm.example" || r.SSH.User != "" || r.SSH.Port != "" || r.SSH.Proxy != nil {
		t.Errorf("vm's reach %+v, %v", r, err)
	}
	if r, err := p.Reach(ctx, "lab"); err != nil || r.SSH != nil || !slices.Equal(r.Exec.Dial, hosts[1].Exec) {
		t.Errorf("lab's reach %+v, %v", r, err)
	}
	if _, err := p.Reach(ctx, "sb"); provider.TypeOf(err) != provider.NotFound {
		t.Errorf("a provider host's reach from static: %v", err)
	}
	for _, err := range []error{p.Start(ctx, "vm"), p.Pause(ctx, "vm"), p.Stop(ctx, "vm"), p.Destroy(ctx, "vm"), p.Extend(ctx, "vm", time.Hour)} {
		if provider.TypeOf(err) != provider.Unsupported {
			t.Errorf("a lifecycle verb: %v", err)
		}
	}
	if _, err := p.Create(ctx, provider.Spec{Name: "new"}); provider.TypeOf(err) != provider.Unsupported {
		t.Errorf("create: %v", err)
	}
}

func isZero(f provider.Facts) bool {
	return f.PauseKeeps == "" && f.StopKeeps == "" && f.SleepsAfter == 0 && f.AwakeWhile == nil && !f.WakesOnDial
}

// A call is bounded by its verb's limit, 30 s for a read, 5 minutes for a
// change and 10 for create, after which it is broken, timed out; a call its
// caller ends has no type. A typed error keeps its type and a limit its
// retry-after; an error of no type, or a type attn doesn't know, is broken;
// so is an answer attn can't use.
func TestFaults(t *testing.T) {
	limit := &provider.Error{Type: provider.Limit, Why: "too many calls", RetryAfter: 90 * time.Second}
	for _, c := range []struct {
		name  string
		verb  provider.Verb
		fault providertest.Fault
		took  time.Duration
		want  provider.Error
	}{
		{"a read that hangs", provider.VerbReach, providertest.Fault{Hang: true}, 30 * time.Second,
			provider.Error{Type: provider.Broken, Why: "timed out after 30s"}},
		{"a change that hangs", provider.VerbStart, providertest.Fault{Hang: true}, 5 * time.Minute,
			provider.Error{Type: provider.Broken, Why: "timed out after 5m0s"}},
		{"a create that hangs", provider.VerbCreate, providertest.Fault{Hang: true}, 10 * time.Minute,
			provider.Error{Type: provider.Broken, Why: "timed out after 10m0s"}},
		{"a limit", provider.VerbList, providertest.Fault{Err: limit}, 0, *limit},
		{"a limit wrapped", provider.VerbStop, providertest.Fault{Err: errorsJoin(limit)}, 0, *limit},
		{"an error of no type", provider.VerbList, providertest.Fault{Err: errors.New("exit status 1")}, 0,
			provider.Error{Type: provider.Broken, Why: "exit status 1"}},
		{"a type attn doesn't know", provider.VerbList, providertest.Fault{Err: &provider.Error{Type: "sulking", Why: "no"}}, 0,
			provider.Error{Type: provider.Broken, Why: "no"}},
		{"a nameless info", provider.VerbInfo, providertest.Fault{Malformed: true}, 0,
			provider.Error{Type: provider.Broken, Why: "it said nothing of itself"}},
		{"machines of one id", provider.VerbList, providertest.Fault{Malformed: true}, 0,
			provider.Error{Type: provider.Broken, Why: "two machines of one id"}},
		{"a reach with no way in", provider.VerbReach, providertest.Fault{Malformed: true}, 0,
			provider.Error{Type: provider.Broken, Why: "a reach gives ssh or exec, one of them"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := fake()
				f.About.Capabilities = provider.Lifecycle()
				f.Faults = map[provider.Verb]providertest.Fault{c.verb: c.fault}
				calls := provider.NewCalls("fake", f, slog.New(slog.DiscardHandler))
				start := time.Now()
				err := call(t.Context(), calls, c.verb)
				got, ok := errors.AsType[*provider.Error](err)
				if !ok || *got != c.want || time.Since(start) != c.took {
					t.Errorf("%v after %s; want %+v after %s", err, time.Since(start), c.want, c.took)
				}
			})
		})
	}
	synctest.Test(t, func(t *testing.T) {
		f := fake()
		f.Faults = map[provider.Verb]providertest.Fault{provider.VerbList: {Hang: true}}
		calls := provider.NewCalls("fake", f, slog.New(slog.DiscardHandler))
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if _, err := calls.List(ctx); !errors.Is(err, context.DeadlineExceeded) || provider.TypeOf(err) != "" {
			t.Errorf("a call its caller ended: %v, %q", err, provider.TypeOf(err))
		}
	})
}

func errorsJoin(err error) error { return errors.Join(errors.New("asking the fake"), err) }

// call calls verb on machine m1 of host sb.
func call(ctx context.Context, c *provider.Calls, verb provider.Verb) error {
	var err error
	switch verb {
	case provider.VerbInfo:
		_, err = c.Info(ctx)
	case provider.VerbList:
		_, err = c.List(ctx)
	case provider.VerbReach:
		_, err = c.Reach(ctx, "sb", "m1")
	case provider.VerbCreate:
		_, err = c.Create(ctx, provider.Spec{Name: "m3"})
	case provider.VerbStart:
		err = c.Start(ctx, "sb", "m1")
	case provider.VerbPause:
		err = c.Pause(ctx, "sb", "m1")
	case provider.VerbStop:
		err = c.Stop(ctx, "sb", "m1")
	case provider.VerbDestroy:
		err = c.Destroy(ctx, "sb", "m1")
	case provider.VerbExtend:
		err = c.Extend(ctx, "sb", "m1", time.Hour)
	}
	return err
}

// A lifecycle verb the provider's capabilities don't name is unsupported,
// and the provider is never asked it.
func TestCapabilities(t *testing.T) {
	f := fake()
	calls := provider.NewCalls("fake", f, slog.New(slog.DiscardHandler))
	if err := calls.Pause(t.Context(), "sb", "m1"); provider.TypeOf(err) != provider.Unsupported || err.Error() != "fake can't pause a machine" {
		t.Errorf("pause: %v", err)
	}
	if err := calls.Start(t.Context(), "sb", "m1"); err != nil {
		t.Errorf("start: %v", err)
	}
	if asked := f.Asked(); !slices.Equal(asked, []provider.Verb{provider.VerbInfo, provider.VerbInfo, provider.VerbStart}) {
		t.Errorf("the fake was asked %q", asked)
	}
}

// extras is a provider that names aliases and checks options, as a
// built-in may.
type extras struct {
	*providertest.Fake
	aliases []string
	refusal error
}

func (e extras) Aliases(string) []string              { return e.aliases }
func (e extras) CheckOptions(map[string]string) error { return e.refusal }
func (extras) Options() []provider.Option             { return []provider.Option{sizeOption} }

var sizeOption = provider.Option{Name: "big", Kind: provider.OptionFlag, Words: "twice the machine"}

// A provider's aliases reach Calls only where config.yaml's ssh: would
// take them, its refusal of options typed, and the options it offers as
// they are, none asking it anything; a provider without them names none,
// refuses nothing and offers nothing.
func TestAliasesAndOptions(t *testing.T) {
	f := fake()
	calls := provider.NewCalls("fake", extras{Fake: f, aliases: []string{"vm+m1@vm.example", "-oProxyCommand=x", "m1 .example", "m1.example"},
		refusal: errors.New("no such size")}, slog.New(slog.DiscardHandler))
	if got := calls.Aliases("m1"); !slices.Equal(got, []string{"vm+m1@vm.example", "m1.example"}) {
		t.Errorf("aliases %q", got)
	}
	if err := calls.CheckOptions(map[string]string{"size": "huge"}); provider.TypeOf(err) != provider.Broken || err.Error() != "no such size" {
		t.Errorf("options: %v", err)
	}
	plain := provider.NewCalls("fake", f, slog.New(slog.DiscardHandler))
	if got := calls.Options(); !slices.Equal(got, []provider.Option{sizeOption}) {
		t.Errorf("options offered: %+v", got)
	}
	if plain.Aliases("m1") != nil || plain.CheckOptions(map[string]string{"size": "huge"}) != nil || plain.Options() != nil {
		t.Error("a provider without them named aliases, or refused or offered options")
	}
	if asked := f.Asked(); len(asked) != 0 {
		t.Errorf("asked %q", asked)
	}
}

// BuiltIn is every provider built in, by name, whether or not a host names
// it.
func TestBuiltIn(t *testing.T) {
	set := provider.ForHosts([]config.Host{{Name: "sb", Provider: "two", Machine: "m1"}, {Name: "box", SSH: "dev@box"}}, config.Providers{},
		provider.Registry{"two": fake(), "one": fake()}, slog.New(slog.DiscardHandler))
	names := make([]string, 0, 2)
	for _, c := range set.BuiltIn() {
		names = append(names, c.Name())
	}
	if !slices.Equal(names, []string{"one", "two"}) {
		t.Errorf("built in: %q", names)
	}
}

// List reads a state attn doesn't know as unknown, and redacts each why.
func TestListCleans(t *testing.T) {
	f := fake()
	f.Machines = []provider.Machine{{ID: "m1", State: "hibernating", Why: "token=abc123 expired"}}
	machines, err := provider.NewCalls("fake", f, slog.New(slog.DiscardHandler)).List(t.Context())
	if err != nil || len(machines) != 1 || machines[0].State != model.MachineUnknown || machines[0].Why != "token=[redacted] expired" {
		t.Errorf("%+v, %v", machines, err)
	}
}

// Every call is logged as provider call, with its provider, host, verb, how
// long it took, its outcome and, failing, its type and redacted why: a
// read at debug, a change at info, any failure at warn; a read its caller
// cancelled at debug, and one its caller's deadline ended at info. Nothing
// of a reach is logged, and a token in a reach or an error is in neither
// the log nor the error returned.
func TestCallsAreLogged(t *testing.T) {
	const planted = "0123456789abcdef0123456789abcdef01234567" // a credential, made up
	f := fake()
	f.Reaches["m1"] = provider.Reach{SSH: &provider.SSHReach{Destination: planted + "@ssh.example"}}
	f.Faults = map[provider.Verb]providertest.Fault{
		provider.VerbStop: {Err: &provider.Error{Type: provider.NeedsYou, Why: "sign in again: token=" + planted}},
		provider.VerbList: {Hang: true},
	}
	logs := &lockedBuffer{}
	calls := provider.NewCalls("fake", f, slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	r, err := calls.Reach(t.Context(), "sb", "m1")
	if err != nil || r.SSH.Destination != planted+"@ssh.example" {
		t.Errorf("reach %+v, %v", r, err)
	}
	if err := calls.Start(t.Context(), "sb", "m1"); err != nil {
		t.Error(err)
	}
	err = calls.Stop(t.Context(), "sb", "m1")
	if provider.TypeOf(err) != provider.NeedsYou || err.Error() != "sign in again: token=[redacted]" {
		t.Errorf("stop: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := calls.List(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("a list cancelled: %v", err)
	}
	ctx, cancel = context.WithTimeout(t.Context(), time.Millisecond)
	defer cancel()
	if _, err := calls.List(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("a list past its caller's deadline: %v", err)
	}
	var lines []map[string]any
	for line := range strings.Lines(logs.String()) {
		var l map[string]any
		if err := json.Unmarshal([]byte(line), &l); err != nil {
			t.Fatal(err)
		}
		delete(l, "time")
		if took, ok := l["took"].(string); !ok || took == "" {
			t.Errorf("took %v", l["took"])
		}
		delete(l, "took")
		lines = append(lines, l)
	}
	want := []map[string]any{
		{"level": "DEBUG", "msg": "provider call", "provider": "fake", "host": "sb", "verb": "reach", "outcome": "ok"},
		{"level": "INFO", "msg": "provider call", "provider": "fake", "host": "sb", "verb": "start", "outcome": "ok"},
		{"level": "WARN", "msg": "provider call", "provider": "fake", "host": "sb", "verb": "stop", "outcome": "error",
			"error_type": "needs-you", "why": "sign in again: token=[redacted]"},
		{"level": "DEBUG", "msg": "provider call", "provider": "fake", "verb": "list", "outcome": "canceled"},
		{"level": "INFO", "msg": "provider call", "provider": "fake", "verb": "list", "outcome": "canceled"},
	}
	if !slices.EqualFunc(lines, want, jsonEqual) {
		t.Errorf("logged %v\nwant %v", lines, want)
	}
	if strings.Contains(logs.String(), planted) || strings.Contains(logs.String(), "ssh.example") {
		t.Errorf("the log holds the reach or the token:\n%s", logs)
	}
}

func jsonEqual(a, b map[string]any) bool {
	x, errX := json.Marshal(a)
	y, errY := json.Marshal(b)
	return errX == nil && errY == nil && bytes.Equal(x, y)
}

// lockedBuffer is a log sink safe for concurrent writes.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// Redact cleans a why for a terminal, takes out every secret it knows, then
// cuts it to 200 runes. Each value below is a credential, made up.
func TestRedact(t *testing.T) {
	long := strings.Repeat("a", 31)
	for _, c := range []struct{ in, want string }{
		{"ssh: connect to host box port 22: Connection refused", "ssh: connect to host box port 22: Connection refused"},
		{"Authorization: Bearer eyJhbGciOi.payload.sig rejected", "Authorization: Bearer [redacted] rejected"},
		{"bearer abc", "Bearer [redacted]"},
		{"GET /v1?token=abc&page=2 failed", "GET /v1?token=[redacted]&page=2 failed"},
		{"api_key=xyz secret=s3cr3t PASSWORD=hunter2", "api_key=[redacted] secret=[redacted] PASSWORD=[redacted]"},
		{"clone https://dev:hunter2@git.example/repo failed", "clone https://[redacted]@git.example/repo failed"},
		{"ssh://dev@box.example refused", "ssh://dev@box.example refused"},
		{"token 0123456789abcdef0123456789abcdef expired", "token [redacted] expired"},
		{"short " + long + " stays", "short " + long + " stays"},
		{"key aGVsbG8gd29ybGQgaGVsbG8gd29ybGQgaGVsbG8gd29ybGQ= gone", "key [redacted] gone"},
		{"line one\nline two\x1b[31m red", "line one line two[31m red"},
		{strings.Repeat("x ", 150) + "0123456789abcdef0123456789abcdef", strings.Repeat("x ", 99) + "x…"},
	} {
		if got := provider.Redact(c.in); got != c.want {
			t.Errorf("Redact(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	cut := strings.Repeat("x", 190) + " 0123456789abcdef0123456789abcdef"
	if got := provider.Redact(cut); strings.Contains(got, "0123456789") {
		t.Errorf("a secret the cut splits survives: %q", got)
	}
}

// Redact takes out a secret in each shape a provider's CLI or API may say
// one, keeping what names it.
func TestRedactShapes(t *testing.T) {
	for _, c := range []struct{ name, in, want string }{
		{"a basic header", "Authorization: Basic ZGV2Omh1bnRlcjI= rejected", "Authorization: Basic [redacted] rejected"},
		{"a header of no scheme", "authorization=hunter2", "authorization=[redacted]"},
		{"a header in JSON", `{"Authorization":"Basic ZGV2Omh1bnRlcjI="}`, `{"Authorization":"Basic [redacted]"}`},
		{"a proxy's header", "Proxy-Authorization: Basic ZGV2Omh1bnRlcjI=", "Proxy-Authorization: Basic [redacted]"},
		{"JSON", `{"token":"abc123def"}`, `{"token":"[redacted]"}`},
		{"JSON, spaced, a value of words", `{"access_token": "correct horse", "expires_in": 3600}`,
			`{"access_token": "[redacted]", "expires_in": 3600}`},
		{"JSON, nested", `{"auth":{"client_secret":"s3cr3t"},"ok":false}`, `{"auth":{"client_secret":"[redacted]"},"ok":false}`},
		{"JSON, not quoted", `{"apikey":12345}`, `{"apikey":[redacted]}`},
		{"single quotes", "{'secret': 'a b c'}", "{'secret': '[redacted]'}"},
		{"YAML", "token: abc", "token: [redacted]"},
		{"YAML's flow", "{token: abc, user: dev}", "{token: [redacted], user: dev}"},
		{"YAML, after a key", "hands_off: true api_key: sk-abc123", "hands_off: true api_key: [redacted]"},
		{"YAML, indented", "auth:\n  passwd: hunter2\n  user: dev", "auth:   passwd: [redacted]   user: dev"},
		{"spaced =", "password = hunter2", "password = [redacted]"},
		{"names in any case", "ApiKey: abc PASSWD=abc Access_Token: abc AuthToken=abc", "ApiKey: [redacted] PASSWD=[redacted] Access_Token: [redacted] AuthToken=[redacted]"},
		{"names joined by - or _", "x-api-key: abc AWS_SECRET_ACCESS_KEY=abc db-password=abc", "x-api-key: [redacted] AWS_SECRET_ACCESS_KEY=[redacted] db-password=[redacted]"},
		{"key", "key: abc, key=def;", "key: [redacted], key=[redacted];"},
		{"a flag", "exe --token abc123 ls", "exe --token [redacted] ls"},
		{"a flag by =", "exe --password=hunter2 ls", "exe --password=[redacted] ls"},
		{"a flag, quoted", "exe --api-key 'sk abc' ls", "exe --api-key [redacted] ls"},
		{"a flag of words joined", "exe --client-secret abc ls", "exe --client-secret [redacted] ls"},
		{"a password holding an @", "clone https://dev:p@ss@git.example/repo failed", "clone https://[redacted]@git.example/repo failed"},
		{"a password holding an @, a port", "https://dev:p@ss@git.example:8443 refused", "https://[redacted]@git.example:8443 refused"},
		{"a made id in a URL's path", "GET https://api.example/v1/machines/0123456789abcdef0123456789abcdef: 404",
			"GET https://api.example/v1/machines/[redacted]: 404"},
	} {
		if got := provider.Redact(c.in); got != c.want {
			t.Errorf("%s: Redact(%q) = %q, want %q", c.name, c.in, got, c.want)
		}
	}
}

// What only looks like a secret stays as it is: a long path, a long name
// in a path, a file named token, a word that ends in key, a flag that names
// a file, ssh's words, a bare user@ and a port.
func TestRedactKeeps(t *testing.T) {
	for _, in := range []string{
		"exec: /Users/someone/projects/some-long-project/bin/kubectl: no such file or directory",
		"open /Users/someone/projects/a-really-long-project-name-for-tests/config.yaml: permission denied",
		"open /Users/someone/.config/exe/token: no such file or directory",
		"read ./keys/key: is a directory",
		"Host key verification failed.",
		"dev@box.example: Permission denied (publickey,password).",
		"a monkey=banana hotkey: ctrl+a keys: check",
		"exe --token-file /Users/someone/.config/exe/session ls",
		"ssh://dev@box.example:22 refused",
		"https://git.example:8443/repo refused",
		"no route to vm+box@vm.exe.xyz",
		"dial tcp 10.0.0.1:22: i/o timeout",
	} {
		if got := provider.Redact(in); got != in {
			t.Errorf("Redact(%q) = %q, want it as it was", in, got)
		}
	}
}

// TypeOf is an *Error's type where attn knows it, and broken for an *Error
// of no type or a type it doesn't know; only no error, or a call its caller
// ended, has none.
func TestTypeOf(t *testing.T) {
	for _, c := range []struct {
		name string
		err  error
		want provider.ErrorType
	}{
		{"none", nil, ""},
		{"canceled", context.Canceled, ""},
		{"a deadline, wrapped", fmt.Errorf("list: %w", context.DeadlineExceeded), ""},
		{"a limit", &provider.Error{Type: provider.Limit}, provider.Limit},
		{"a limit, wrapped", fmt.Errorf("list: %w", &provider.Error{Type: provider.Limit}), provider.Limit},
		{"an error of no type", errors.New("exit status 1"), provider.Broken},
		{"an *Error of no type", &provider.Error{Why: "x"}, provider.Broken},
		{"an *Error of a type attn doesn't know", &provider.Error{Type: "sulking"}, provider.Broken},
	} {
		if got := provider.TypeOf(c.err); got != c.want {
			t.Errorf("%s: TypeOf(%v) = %q, want %q", c.name, c.err, got, c.want)
		}
	}
}

// ForHosts binds ssh: and exec: hosts to static and a provider: host to its
// built-in, or to none where this build lacks it; Reach goes to the host's
// provider by its machine.
func TestForHosts(t *testing.T) {
	ctx := t.Context()
	all := append(slices.Clone(hosts), config.Host{Name: "ghost", Provider: "nosuch", Machine: "m1", Idle: config.Idle{Policy: config.IdleKeep}})
	f := fake()
	set := provider.ForHosts(all, config.Providers{HandsOff: true}, provider.Registry{"fake": f}, slog.New(slog.DiscardHandler))
	if !set.HandsOff() {
		t.Error("not hands-off")
	}
	if r, err := set.Reach(ctx, "vm"); err != nil || r.SSH.Destination != "dev@vm.example" {
		t.Errorf("vm: %+v, %v", r, err)
	}
	if r, err := set.Reach(ctx, "sb"); err != nil || r.SSH.Destination != "dev@m1.example" || !slices.Equal(f.Asked(), []provider.Verb{provider.VerbReach}) {
		t.Errorf("sb, by its provider's reach: %+v, %v; the fake asked %q", r, err, f.Asked())
	}
	if _, err := set.Reach(ctx, "ghost"); provider.TypeOf(err) != provider.Unsupported || err.Error() != "no provider nosuch in this build" {
		t.Errorf("ghost: %v", err)
	}
	if _, err := set.Reach(ctx, "nowhere"); provider.TypeOf(err) != provider.NotFound {
		t.Errorf("a host it doesn't hold: %v", err)
	}
	for host, want := range map[string]struct {
		provider string
		lacking  bool
	}{"vm": {"static", false}, "lab": {"static", false}, "sb": {"fake", false}, "ghost": {"nosuch", true}, "nowhere": {"", false}} {
		if p, lacking := set.Lacking(host); p != want.provider || lacking != want.lacking {
			t.Errorf("Lacking(%s) = %s, %t", host, p, lacking)
		}
	}
	if provider.ForHosts(nil, config.Providers{}, provider.Registry{}, slog.New(slog.DiscardHandler)).HandsOff() {
		t.Error("hands-off where providers: says false")
	}
}

// Known is a static host's reach, resolved as the set was built, or why
// attn can't use it, with no call: nothing is logged, even at debug. Any
// other host's reach isn't known, its provider never asked.
func TestKnown(t *testing.T) {
	all := append(slices.Clone(hosts), config.Host{Name: "ghost", Provider: "nosuch", Machine: "m1"}, config.Host{Name: "bare"})
	f := fake()
	f.Faults = map[provider.Verb]providertest.Fault{provider.VerbReach: {Hang: true}, provider.VerbInfo: {Hang: true}}
	logs := &lockedBuffer{}
	set := provider.ForHosts(all, config.Providers{}, provider.Registry{"fake": f}, slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	if r, known, err := set.Known("vm"); !known || err != nil || r.Exec != nil || r.SSH.Destination != "dev@vm.example" {
		t.Errorf("vm: %+v, %t, %v", r, known, err)
	}
	if r, known, err := set.Known("lab"); !known || err != nil || r.SSH != nil || !slices.Equal(r.Exec.Dial, hosts[1].Exec) {
		t.Errorf("lab: %+v, %t, %v", r, known, err)
	}
	if r, known, err := set.Known("bare"); !known || provider.TypeOf(err) != provider.Broken || err.Error() != "an exec reach without a command" ||
		r.SSH != nil || r.Exec != nil {
		t.Errorf("a host with no way in: %+v, %t, %v", r, known, err)
	}
	for _, host := range []string{"sb", "ghost", "nowhere"} {
		if r, known, err := set.Known(host); known || err != nil || r.SSH != nil || r.Exec != nil {
			t.Errorf("%s: %+v, %t, %v", host, r, known, err)
		}
	}
	if asked := f.Asked(); len(asked) != 0 || logs.String() != "" {
		t.Errorf("the fake was asked %q; logged %s", asked, logs)
	}
}

// Plain is a reach's destination for ssh as config.yaml's ssh: is taken:
// nothing beside it, and checked as config.yaml checks it, never named in
// its words.
func TestPlain(t *testing.T) {
	if dest, err := (provider.SSHReach{Destination: "vm+box@vm.exe.xyz"}).Plain(); err != nil || dest != "vm+box@vm.exe.xyz" {
		t.Errorf("%q, %v", dest, err)
	}
	for _, r := range []provider.SSHReach{
		{Destination: "dev@box", User: "root"},
		{Destination: "dev@box", Port: "2222"},
		{Destination: "dev@box", Proxy: []string{"/usr/bin/ssh", "-W", "%h:%p", "jump"}},
		{Destination: "-oProxyCommand=secret"},
		{Destination: "dev@box secret"},
	} {
		if _, err := r.Plain(); provider.TypeOf(err) != provider.Broken || strings.Contains(err.Error(), "secret") {
			t.Errorf("%+v: %v", r, err)
		}
	}
}
