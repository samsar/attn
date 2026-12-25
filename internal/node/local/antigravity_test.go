package local

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/adapter/antigravity"
	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/platform"
	"github.com/samsar/attn/internal/procutil"
)

// The end of any harness's sign-in has the node ask every harness anew, and says so as if
// each had been asked for. agy's keyring there, which doesn't answer, is asked no more for
// that: each question would cost every agy on that host its keyring for an hour.
func TestAnothersSignInLeavesAgysKeyringAlone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		home, work, began := t.TempDir(), t.TempDir(), time.Now()
		env := []string{"HOME=" + home, "PATH=/bin", "DBUS_SESSION_BUS_ADDRESS=unix:path=/run/user/1000/bus"}
		var mu sync.Mutex
		var file, keyring []time.Duration // when agy looked there
		agy := antigravity.New(antigravity.Config{
			Bin: "/opt/agy", OS: "linux", OnHost: true, WorkDir: work, Home: filepath.Join(home, ".gemini"),
			LookPath:  func(string) (string, error) { return "", errors.New("none") },
			Processes: func() ([]platform.Proc, error) { return nil, nil },
			Run: func(_ context.Context, c procutil.Cmd) ([]byte, error) {
				if !slices.Equal(c.Args, []string{"login", "--status"}) {
					return nil, errors.New("not asked here")
				}
				looks, takes := &keyring, 5200*time.Millisecond
				if slices.Contains(c.Env, "AGY_CLI_FORCE_FILE_TOKEN_STORAGE=1") {
					looks, takes = &file, 200*time.Millisecond
				}
				mu.Lock()
				*looks = append(*looks, time.Since(began).Round(time.Minute))
				mu.Unlock()
				time.Sleep(takes)
				return nil, &procutil.ExitError{Code: 1, Stdout: []byte("Error: not signed in; run 'agy login' to sign in\n")}
			},
		})
		n := startBeside(t, &fakeObserver{auths: []harness.Auth{{SignedIn: true}}}, agy, Options{
			Runtime: &fakeRuntime{},
			Served:  &Served{LoginEnv: func(context.Context) ([]string, error) { return env, nil }},
		})
		time.Sleep(10 * time.Second)
		for range 4 {
			time.Sleep(75 * time.Minute)
			n.LookAtSignIn()
			time.Sleep(10 * time.Second)
			synctest.Wait()
			if in := signedIn(n, antigravity.ID); in != nil {
				t.Errorf("signed in %t, want unknown", *in)
			}
		}
		mu.Lock()
		defer mu.Unlock()
		if !slices.Equal(keyring, []time.Duration{0}) || !slices.Contains(file, 75*time.Minute) {
			t.Errorf("the keyring was asked at %v, want once in 5 hours, as the node starts; the file at %v", keyring, file)
		}
	})
}
