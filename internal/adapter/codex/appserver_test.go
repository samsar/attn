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
	in := bufio.NewScanner(os.Stdin)
	for in.Scan() {
		switch line := in.Text(); {
		case strings.Contains(line, `"initialize"`):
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
			if held := os.Getenv("ATTN_TEST_HOLDER"); held != "" {
				if err := leaveHolder(held); err != nil {
					return 66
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
				fmt.Println(`{"id":2,"error":{"code":-32600,"message":"PLANTED"}}`)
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

// leaveHolder starts a process that outlives this one, and its group, with
// its output open, and writes its pid to path.
func leaveHolder(path string) error {
	cmd := exec.Command(os.Args[0])
	cmd.Env = []string{fakeMode + "=holds its output"}
	cmd.Stdout = os.Stdout
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	if err := os.WriteFile(path+".tmp", []byte(strconv.Itoa(cmd.Process.Pid)), 0o600); err != nil {
		return err
	}
	return os.Rename(path+".tmp", path)
}

func (h *testHome) ask(ctx context.Context, mode string, env ...string) (Usage, error) {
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
			go func() { // the time runs out once the holder is there
				for ctx.Err() == nil {
					if _, err := os.Stat(held); err == nil {
						cancel()
					}
					time.Sleep(time.Millisecond)
				}
			}()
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
		b, err := os.ReadFile(held)
		if err != nil {
			t.Fatal(err)
		}
		pid, err := strconv.Atoi(string(b))
		if err != nil {
			t.Fatal(err)
		}
		if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
			t.Errorf("%s: the holder was gone: %v", mode, err)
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
	if len(u.Limits) != 2 || u.Limits[1].ID != "codex_other" || u.Limits[1].Name != "fake-model" || u.Limits[0].ReadAt.Before(before) {
		t.Errorf("usage = %+v", u)
	}
	if s := fmt.Sprintf("%+v", u); strings.Contains(s, "PLANTED") {
		t.Errorf("more of the answer than its limits: %s", s)
	}
}

func TestAskUsageFails(t *testing.T) {
	h := newHome(t)
	if _, err := h.ask(t.Context(), "signed out"); !errors.Is(err, ErrNoLimits) {
		t.Errorf("signed out: %v", err)
	}
	if _, err := h.ask(t.Context(), "breaks"); err == nil || errors.Is(err, ErrNoLimits) || !strings.Contains(err.Error(), "-32603") || strings.Contains(err.Error(), "PLANTED") {
		t.Errorf("refused for another reason: %v", err)
	}
	if _, err := h.ask(t.Context(), "another form"); err == nil || !strings.Contains(err.Error(), "form") || strings.Contains(err.Error(), "PLANTED") {
		t.Errorf("an answer of another form: %v", err)
	}
	if _, err := h.ask(t.Context(), "exits"); err == nil || !strings.Contains(err.Error(), "exit status 3") || strings.Contains(err.Error(), "PLANTED") {
		t.Errorf("no answer: %v", err)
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
	a, err := exchange(&brokenPipe{}, strings.NewReader("{\"id\":1}\nnot JSON\n"), "")
	if a != nil || !errors.Is(err, io.ErrClosedPipe) {
		t.Errorf("exchange = %+v, %v", a, err)
	}
	if a, err = exchange(&brokenPipe{}, strings.NewReader(strings.Repeat("x", 2*maxAnswer)), ""); a != nil || !errors.Is(err, bufio.ErrTooLong) {
		t.Errorf("a line without end: %+v, %v", a, err)
	}
}
