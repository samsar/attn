// Package scripts tests the scripts attn publishes.
package scripts

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// releases serves three of attn's releases as GitHub does, v0.5.1 the newest,
// each with an attn that says its version. A sum of "" is the archive's own.
func releases(t *testing.T, sum string) string {
	t.Helper()
	name := fmt.Sprintf("attn_%s_%s.tar.gz", runtime.GOOS, runtime.GOARCH)
	mux := http.NewServeMux()
	mux.Handle("GET /latest", http.RedirectHandler("/tag/v0.5.1", http.StatusFound))
	mux.HandleFunc("GET /tag/", func(http.ResponseWriter, *http.Request) {})
	for _, version := range []string{"v0.4.9", "v0.5.0", "v0.5.1"} {
		archive := archiveOf(t, version)
		sums := sum
		if sums == "" {
			sums = fmt.Sprintf("%x", sha256.Sum256(archive))
		}
		mux.HandleFunc("GET /download/"+version+"/"+name, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(archive) })
		mux.HandleFunc("GET /download/"+version+"/checksums.txt", func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprintf(w, "%064d  attn_other.tar.gz\n%s  %s\n", 0, sums, name)
		})
	}
	s := httptest.NewServer(mux)
	t.Cleanup(s.Close)
	return s.URL
}

func archiveOf(t *testing.T, version string) []byte {
	t.Helper()
	var b bytes.Buffer
	gz := gzip.NewWriter(&b)
	tw := tar.NewWriter(gz)
	body := "#!/bin/sh\necho attn " + version + "\n"
	if err := tw.WriteHeader(&tar.Header{Name: "attn", Mode: 0o755, Size: int64(len(body))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write([]byte(body)); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// install runs the script in home with env, and what it says.
func install(t *testing.T, home, url string, args []string, env ...string) (string, error) {
	t.Helper()
	for _, tool := range []string{"curl", "tar"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("no %s here", tool)
		}
	}
	cmd := exec.CommandContext(t.Context(), "sh", append([]string{"install.sh"}, args...)...)
	cmd.Env = append([]string{"HOME=" + home, "PATH=/usr/bin:/bin:/usr/sbin:/sbin", "ATTN_RELEASES=" + url, "ATTN_AS_ROOT=1"}, env...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func TestInstall(t *testing.T) {
	home, url := t.TempDir(), releases(t, "")
	bin := filepath.Join(home, ".local/bin/attn")
	entries := func() int {
		in, err := os.ReadDir(home)
		if err != nil {
			t.Fatal(err)
		}
		return len(in)
	}
	runs := func(want string) {
		t.Helper()
		if out, err := exec.CommandContext(t.Context(), bin).Output(); err != nil || strings.TrimSpace(string(out)) != want {
			t.Errorf("%s says %q, %v; want %q", bin, out, err, want)
		}
	}

	out, err := install(t, home, url, []string{"--dry-run"})
	if err != nil || !strings.Contains(out, "attn v0.5.1") || !strings.Contains(out, "Nothing has changed") || entries() != 0 {
		t.Fatalf("a dry run: %v, %d files\n%s", err, entries(), out)
	}
	if out, err = install(t, home, url, nil, "ATTN_VERSION=v0.5.0"); err != nil || !strings.Contains(out, `export PATH="$HOME/.local/bin:$PATH"`) {
		t.Fatalf("%v\n%s", err, out)
	}
	runs("attn v0.5.0")
	for range 2 { // the second finds the version there
		if out, err = install(t, home, url, nil, "PATH=/usr/bin:/bin:/usr/sbin:/sbin:"+filepath.Dir(bin)); err != nil || strings.Contains(out, "export PATH") {
			t.Fatalf("%v\n%s", err, out)
		}
		runs("attn v0.5.1")
	}
	// Of the versions, the one before stays, which a daemon may still run, and
	// the ones before that go.
	if out, err = install(t, home, url, nil, "ATTN_VERSION=v0.4.9", "ATTN_UPGRADING=1"); err != nil || strings.Contains(out, "Next: attn setup") {
		t.Fatalf("%v\n%s", err, out)
	}
	if kept, err := filepath.Glob(filepath.Join(home, ".local/share/attn/versions/*")); err != nil || len(kept) != 2 || filepath.Base(kept[0]) != "0.4.9" || filepath.Base(kept[1]) != "0.5.1" {
		t.Errorf("kept %q, %v", kept, err)
	}
	if entries() != 1 {
		t.Errorf("%d entries in the home, want .local alone", entries())
	}
	if left, err := filepath.Glob(filepath.Join(home, ".local/share/attn/versions/.new*")); err != nil || len(left) > 0 {
		t.Errorf("left behind: %q, %v", left, err)
	}
}

// ~/.local/bin may be a link into a folder of your own.
func TestInstallWhereBinIsALink(t *testing.T) {
	home, url := t.TempDir(), releases(t, "")
	yours := filepath.Join(home, "dotfiles", "bin")
	if err := errors.Join(os.MkdirAll(yours, 0o700), os.Mkdir(filepath.Join(home, ".local"), 0o700), os.Symlink(yours, filepath.Join(home, ".local/bin"))); err != nil {
		t.Fatal(err)
	}
	if out, err := install(t, home, url, nil); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if out, err := exec.CommandContext(t.Context(), filepath.Join(yours, "attn")).Output(); err != nil || strings.TrimSpace(string(out)) != "attn v0.5.1" {
		t.Errorf("it says %q, %v", out, err)
	}
}

func TestInstallRefuses(t *testing.T) {
	good := releases(t, "")
	write := func(path, text string) func(string) {
		return func(home string) {
			path := filepath.Join(home, path)
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(text), 0o755); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, tt := range []struct {
		name, url, want string
		before          func(home string)
		env             string
	}{
		{"an archive that isn't the release's", releases(t, strings.Repeat("0", 64)), "nothing was installed", nil, ""},
		{"no release", good + "/nosuch", "couldn't learn the newest version", nil, ""},
		{"a host of another attn", good, "a host of an attn elsewhere", write(".attn/node/install.json", "{}"), ""},
		{"a file of yours in its place", good, "isn't this script's", write(".local/bin/attn", "yours"), ""},
		{"another attn on PATH", good, "another attn is on your PATH", write("bin/attn", "#!/bin/sh\n"), "PATH=/usr/bin:/bin:/usr/sbin:/sbin:%s/bin"},
		{"Homebrew's attn", good, "brew upgrade attn", write("Cellar/attn/1/bin/attn", "#!/bin/sh\n"), "PATH=/usr/bin:/bin:/usr/sbin:/sbin:%s/Cellar/attn/1/bin"},
		{"a version that is a path", good, "isn't a version", nil, "ATTN_VERSION=v1/../../x"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if tt.before != nil {
				tt.before(home)
			}
			out, err := install(t, home, tt.url, nil, strings.ReplaceAll(tt.env, "%s", home))
			if err == nil || !strings.Contains(out, tt.want) {
				t.Errorf("%v, no %q:\n%s", err, tt.want, out)
			}
			if in, err := filepath.Glob(filepath.Join(home, ".local/share/attn/versions/[0-9]*")); err != nil || len(in) > 0 {
				t.Errorf("installed %q, %v", in, err)
			}
		})
	}
}
