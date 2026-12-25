package codex

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
)

// fakeMode has the test binary stand in for `codex app-server`.
const fakeMode = "ATTN_TEST_CODEX"

func TestMain(m *testing.M) {
	switch mode := os.Getenv(fakeMode); mode {
	case "":
	case "holds its output":
		time.Sleep(time.Minute) // the test ends it long before
		os.Exit(0)
	default:
		if errand, ok := strings.CutPrefix(mode, errandMode); ok {
			os.Exit(fakeErrand(errand))
		}
		os.Exit(fakeAppServer(mode))
	}
	os.Exit(m.Run())
}

// fakeAppServer answers as Codex's does: only while its input is open.
func fakeAppServer(mode string) int {
	if len(os.Args) != 2 || os.Args[1] != "app-server" {
		return 64
	}
	fmt.Fprintln(os.Stderr, "PLANTED-stderr")
	if err := noteAsked(); err != nil {
		return 67
	}
	in := bufio.NewScanner(os.Stdin)
	experimental := false
	for in.Scan() {
		switch line := in.Text(); {
		case strings.Contains(line, `"thread/queue/`):
			if err := answerOfQueue(mode, line, experimental); err != nil {
				return 68
			}
		case strings.Contains(line, `"initialize"`):
			if mode == "exits at hello" {
				return 1
			}
			experimental = strings.Contains(line, `"capabilities":{"experimentalApi":true}`)
			fmt.Printf(`{"id":1,"result":{"codexHome":%q}}`+"\n", os.Getenv("CODEX_HOME"))
			fmt.Println(`{"method":"account/updated","params":{"id":2,"email":"PLANTED"}}`)
			fmt.Println(`{"id":2,"method":"a/request/of/its/own","params":{}}`)
		case strings.Contains(line, `"hooks/list"`):
			b, err := os.ReadFile(os.Getenv("ATTN_TEST_ANSWER"))
			if err != nil || !strings.Contains(line, fmt.Sprintf(`"cwds":[%q]`, os.Getenv("CODEX_HOME"))) {
				return 65
			}
			fmt.Printf(`{"id":2,"result":%s}`+"\n", strings.ReplaceAll(string(b), "\n", ""))
		case strings.Contains(line, "account/rateLimits/read"):
			for holder, attr := range map[string]*syscall.SysProcAttr{"ATTN_TEST_HOLDER": {Setsid: true}, "ATTN_TEST_CHILD": nil} {
				if held := os.Getenv(holder); held != "" {
					if err := leaveHolder(held, attr); err != nil {
						return 66
					}
				}
			}
			switch mode {
			case "answer":
				b, err := os.ReadFile(os.Getenv("ATTN_TEST_ANSWER"))
				if err != nil {
					return 65
				}
				fmt.Printf(`{"id":2,"result":%s}`+"\n", strings.ReplaceAll(string(b), "\n", ""))
			case "signed out":
				fmt.Println(`{"id":2,"error":{"code":-32600,"message":"chatgpt authentication required to read rate limits, PLANTED"}}`)
			case "doesn't know it":
				fmt.Println(`{"id":2,"error":{"code":-32600,"message":"Invalid request: unknown variant PLANTED"}}`)
			case "breaks":
				fmt.Println(`{"id":2,"error":{"code":-32603,"message":"PLANTED"}}`)
			case "another form":
				fmt.Println(`{"id":2,"result":["PLANTED"`)
				fmt.Println(`{"id":2}`)
			case "exits":
				return 3
			case "silent":
			}
		}
	}
	// It ends as its input does: a caller that closed it early gets nothing.
	return 0
}

// noteAsked adds a line to the file ATTN_TEST_ASKED names, if any.
func noteAsked() error {
	path := os.Getenv("ATTN_TEST_ASKED")
	if path == "" {
		return nil
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(f, os.Getenv("CODEX_HOME"))
	return errors.Join(err, f.Close())
}

// leaveHolder starts a process, as attr has it, that would outlive this one
// with its output open, and writes its pid to path.
func leaveHolder(path string, attr *syscall.SysProcAttr) error {
	cmd := exec.Command(os.Args[0])
	cmd.Env = []string{fakeMode + "=holds its output"}
	cmd.Stdout = os.Stdout
	cmd.SysProcAttr = attr
	if err := cmd.Start(); err != nil {
		return err
	}
	if err := os.WriteFile(path+".tmp", []byte(strconv.Itoa(cmd.Process.Pid)), 0o600); err != nil {
		return err
	}
	return os.Rename(path+".tmp", path)
}

func (h *testHome) ask(ctx context.Context, mode string, env ...string) (harness.Usage, error) {
	h.t.Helper()
	answer, err := filepath.Abs("testdata/rate-limits-0.180.0/read-synthetic-second-limit.json")
	if err != nil {
		h.t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		h.t.Fatal(err)
	}
	return h.read.AskUsage(ctx, exe, append([]string{fakeMode + "=" + mode, "ATTN_TEST_ANSWER=" + answer, "CODEX_HOME=/elsewhere"}, env...))
}

// What the app-server leaves behind may hold its output open for good, and
// keeps nobody waiting, answered or not.
func TestAskUsageOutlivedByAnother(t *testing.T) {
	for _, mode := range []string{"answer", "silent"} {
		h := newHome(t)
		held := filepath.Join(h.dir, "holder")
		ctx, cancel := context.WithCancel(t.Context())
		if mode == "silent" {
			go cancelOnce(ctx, cancel, held)
		}
		began := time.Now()
		u, err := h.ask(ctx, mode, "ATTN_TEST_HOLDER="+held)
		if took := time.Since(began); took > askTimeout {
			t.Errorf("%s: took %v", mode, took)
		}
		cancel()
		if mode == "answer" && (err != nil || len(u.Limits) != 2) {
			t.Errorf("%s: %+v, %v", mode, u, err)
		}
		if mode == "silent" && !errors.Is(err, context.Canceled) {
			t.Errorf("%s: %v", mode, err)
		}
		if err := syscall.Kill(pidIn(t, held), syscall.SIGKILL); err != nil {
			t.Errorf("%s: the holder was gone: %v", mode, err)
		}
	}
}

// cancelOnce runs ctx's time out once there is a file at path.
func cancelOnce(ctx context.Context, cancel context.CancelFunc, path string) {
	for ctx.Err() == nil {
		if _, err := os.Stat(path); err == nil {
			cancel()
		}
		time.Sleep(time.Millisecond)
	}
}

func pidIn(t *testing.T, path string) int {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(string(b))
	if err != nil {
		t.Fatal(err)
	}
	return pid
}

// When its time is up, what the app-server started ends with it.
func TestAskUsageEndsItsChildren(t *testing.T) {
	h := newHome(t)
	child := filepath.Join(h.dir, "child")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go cancelOnce(ctx, cancel, child)
	if _, err := h.ask(ctx, "silent", "ATTN_TEST_CHILD="+child); !errors.Is(err, context.Canceled) {
		t.Errorf("ask: %v", err)
	}
	pid := pidIn(t, child)
	for deadline := time.Now().Add(10 * time.Second); syscall.Kill(pid, 0) == nil; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("its child is still there")
		}
	}
}

func TestAskUsage(t *testing.T) {
	h := newHome(t)
	before := time.Now()
	u, err := h.ask(t.Context(), "answer")
	if err != nil {
		t.Fatal(err)
	}
	if u.State != model.UsageCached || len(u.Limits) != 2 || u.Limits[0].ID != mainLimit || u.Limits[1].ID != "codex_other" || u.Limits[1].Name != "fake-model" {
		t.Errorf("usage = %+v", u)
	}
	if u.FetchedAt.Before(before.Round(0)) || !u.Limits[0].ReportedAt.Equal(u.FetchedAt) {
		t.Errorf("fetched at %v, reported at %v, asked after %v", u.FetchedAt, u.Limits[0].ReportedAt, before)
	}
	unplanted(t, "the answer", u, nil)
}

// Without a ChatGPT account there are no limits, which is an answer.
func TestAskUsageOfNoAccount(t *testing.T) {
	u, err := newHome(t).ask(t.Context(), "signed out")
	if err != nil || u.State != model.UsageNoAccount || u.FetchedAt.IsZero() || len(u.Limits) != 0 {
		t.Errorf("usage = %+v, %v", u, err)
	}
}

func TestAskUsageFails(t *testing.T) {
	h := newHome(t)
	for mode, want := range map[string]string{
		"doesn't know it": "refused (code -32600)", "breaks": "refused (code -32603)", "another form": "isn't of a form attn knows", "exits": "exit status 3",
	} {
		if u, err := h.ask(t.Context(), mode); err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), planted) || u.State != "" {
			t.Errorf("%s: %+v, %v", mode, u, err)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	if _, err := h.ask(ctx, "silent"); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("no answer in time: %v", err)
	}
	gone := filepath.Join(h.dir, "no", "codex")
	if _, err := h.read.AskUsage(t.Context(), gone, nil); err == nil || strings.Contains(err.Error(), h.dir) {
		t.Errorf("no Codex: %v", err)
	}
}

type brokenPipe struct{ closed bool }

func (*brokenPipe) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }
func (b *brokenPipe) Close() error            { b.closed = true; return nil }

// What can't be asked is an error, whatever came before.
func TestExchangeWithoutAnAnswer(t *testing.T) {
	a, sent, err := exchange(&brokenPipe{}, strings.NewReader("{\"id\":1}\nnot JSON\n"), "", "")
	if a != nil || !sent || !errors.Is(err, io.ErrClosedPipe) {
		t.Errorf("exchange = %+v, sent %t, %v", a, sent, err)
	}
	if a, sent, err = exchange(&brokenPipe{}, strings.NewReader(strings.Repeat("x", 2*maxAnswer)), "", ""); a != nil || sent || !errors.Is(err, bufio.ErrTooLong) {
		t.Errorf("a line without end: %+v, sent %t, %v", a, sent, err)
	}
}

type written struct{ strings.Builder }

func (*written) Close() error { return nil }

// Nothing is asked until the app-server has answered hello, so one that never
// did can't have done what it was to be asked.
func TestExchangeAsksOnceGreeted(t *testing.T) {
	for _, tt := range []struct {
		out, in string
		sent    bool
		answer  int
	}{
		{"", "hello", false, 0},
		{`{"method":"a/notification"}`, "hello", false, 0},
		{`{"id":2,"result":{}}`, "hello", false, 0},
		{`{"id":1,"error":{"code":-32600}}`, "hello", false, helloID},
		{`{"id":1,"result":{}}`, "hello asked", true, 0},
		{`{"id":1,"result":{}}` + "\n" + `{"id":2,"result":{}}`, "hello asked", true, askID},
	} {
		var in written
		a, sent, err := exchange(&in, strings.NewReader(tt.out), "hello", " asked")
		if err != nil || sent != tt.sent || in.String() != tt.in || (a == nil) != (tt.answer == 0) || a != nil && a.ID != tt.answer {
			t.Errorf("%s: %+v, sent %t, wrote %q, %v", tt.out, a, sent, in.String(), err)
		}
	}
}
