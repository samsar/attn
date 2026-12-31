package antigravity

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/node"
)

// standIn is an executable agy, which no test runs, and a home of yours with
// agy's in it.
func standIn(t *testing.T) (bin, yours string) {
	t.Helper()
	bin, yours = filepath.Join(t.TempDir(), "agy"), t.TempDir()
	if err := os.WriteFile(bin, nil, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(yours, homeName), 0o700); err != nil {
		t.Fatal(err)
	}
	return bin, yours
}

func TestLaunch(t *testing.T) {
	bin, yours := standIn(t)
	a := New(Config{Bin: bin, Home: filepath.Join(yours, homeName)})
	args := []string{"--dangerously-skip-permissions", "--model", "m", "--new-project", "-i", "look"}
	env := []string{"PATH=/bin", "HOME=" + yours, "AGY_CLI_THEME=dark", "GEMINI_API_KEY=k"}
	for _, tt := range []struct {
		name string
		spec node.RunSpec
		argv []string
	}{
		{"a bare start", node.RunSpec{}, []string{"--no-server"}},
		{"a start", node.RunSpec{Args: args}, append([]string{"--no-server"}, args...)},
		{"one afresh, whose id is agy's to give", node.RunSpec{Begin: convA, Args: Carried(args)}, []string{"--no-server", "--dangerously-skip-permissions", "--model", "m"}},
		{"a bare resume", node.RunSpec{Resume: convA}, []string{"--conversation", convA, "--no-server"}},
		{"a resume", node.RunSpec{Resume: convA, Args: Carried(args)}, []string{"--conversation", convA, "--no-server", "--dangerously-skip-permissions", "--model", "m"}},
	} {
		tt.spec.Env = append(slices.Clone(env), "ANTIGRAVITY_CONVERSATION_ID=x", "ANTIGRAVITY_CSRF_TOKEN=t")
		cmd, err := a.Launch(tt.spec)
		if err != nil || !slices.Equal(cmd.Argv, append([]string{bin}, tt.argv...)) || !slices.Equal(cmd.Env, env) {
			t.Errorf("%s: %q in %q, %v; want %q", tt.name, cmd.Argv, cmd.Env, err, tt.argv)
		}
		if cmd.Says != "" {
			t.Errorf("%s: its card says %q", tt.name, cmd.Says)
		}
	}
}

// agy keeps its conversations in its home, so attn starts none that has another
// than the one attn reads.
func TestLaunchInAnotherHome(t *testing.T) {
	bin, yours := standIn(t)
	_, other := standIn(t)
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(yours, link); err != nil {
		t.Fatal(err)
	}
	read := filepath.Join(yours, homeName)
	a := New(Config{Bin: bin, Home: read})
	for _, tt := range []struct {
		name    string
		env     []string
		refused string
	}{
		{"none told", []string{"PATH=/bin"}, ""},
		{"yours", []string{"HOME=" + yours + "/"}, ""},
		{"a link to it", []string{"HOME=" + link}, ""},
		{"another", []string{"HOME=" + other}, filepath.Join(other, homeName)},
		{"one that isn't there", []string{"HOME=" + yours + "/gone"}, filepath.Join(yours, "gone", homeName)},
	} {
		for _, spec := range []node.RunSpec{{}, {Resume: convA}} {
			spec.Env = tt.env
			_, err := a.Launch(spec)
			if tt.refused == "" && err != nil {
				t.Errorf("%s: %v", tt.name, err)
			}
			if tt.refused != "" && (!errors.Is(err, node.ErrCantStart) || !strings.Contains(err.Error(), read+",") || !strings.Contains(err.Error(), tt.refused+",")) {
				t.Errorf("%s: %v, want it refused, naming both homes", tt.name, err)
			}
		}
	}
}

func TestLaunchWithoutAgy(t *testing.T) {
	gone := filepath.Join(t.TempDir(), "agy")
	for _, tt := range []struct {
		cfg  Config
		want string
	}{
		{Config{LookPath: func(string) (string, error) { return "", errors.New("none") }}, "attn can't find agy: ATTN_AGY_BIN"},
		{Config{Bin: gone}, "attn can't find agy at " + gone + ": ATTN_AGY_BIN"},
	} {
		if _, err := New(tt.cfg).Launch(node.RunSpec{}); !errors.Is(err, node.ErrCantStart) || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("err = %v, want %q", err, tt.want)
		}
	}
}

// An agy from before those attn has looked at is started by none, once its version
// is known; one whose version isn't known is.
func TestLaunchAnOldAgy(t *testing.T) {
	for version, starts := range map[string]bool{"": true, "1.6.3": true, "1.6.4": true, "2.0.0": true, "1.6.2": false, "1.5.10": false} {
		bin, _ := standIn(t)
		a := New(Config{Bin: bin})
		info, err := os.Stat(bin)
		if err != nil {
			t.Fatal(err)
		}
		a.versions.last = versionRead{file: info, version: version, at: time.Now(), wait: time.Hour}
		_, err = a.Launch(node.RunSpec{})
		if starts && err != nil {
			t.Errorf("%q: %v", version, err)
		}
		if !starts && (!errors.Is(err, node.ErrCantStart) || !strings.Contains(err.Error(), "attn starts agy 1.6.3 or later, and "+bin+" is "+version+": run agy update")) {
			t.Errorf("%q: %v, want it refused", version, err)
		}
	}
}

// Starts at the same moment, as resumes are after a restart, look at the same folders:
// one that asks while another's look is out goes by the answer to that. None waits
// longer for a folder that hangs than a look does, however many there are, and once it
// answers they start again.
func TestLaunchesAtTheSameMoment(t *testing.T) {
	bin, yours := standIn(t)
	link := filepath.Join(t.TempDir(), "link")
	info, err := os.Stat(bin)
	if err := errors.Join(err, os.Symlink(yours, link)); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct{ name, hangs, refused string }{
		{"agy's folder", bin, "the folder of " + bin + " doesn't answer in time: try again in a moment"},
		{"a home reached by a link", filepath.Join(link, homeName), "attn's daemon reads Antigravity's home"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var held atomic.Pointer[chan struct{}]
				a := New(Config{Bin: bin, Home: filepath.Join(yours, homeName), Stat: func(path string) (fs.FileInfo, error) {
					if hang := held.Load(); hang != nil && path == tt.hangs {
						<-*hang
					}
					return os.Stat(path)
				}})
				a.versions.last = versionRead{file: info, version: OldestVersion, at: time.Now(), wait: time.Hour}
				launch := func() <-chan error {
					said := make(chan error, 1)
					go func() {
						_, err := a.Launch(node.RunSpec{Env: []string{"HOME=" + link}})
						said <- err
					}()
					synctest.Wait() // it looks, or has its answer
					return said
				}

				hang := make(chan struct{})
				held.Store(&hang)
				first, second := launch(), launch()
				held.Store(nil)
				close(hang)
				for i, said := range []<-chan error{first, second} {
					if err := <-said; err != nil {
						t.Errorf("start %d of two at once: %v", i+1, err)
					}
				}

				hang = make(chan struct{})
				held.Store(&hang)
				began := time.Now()
				for range 2 {
					starts := make([]<-chan error, maxStuck+1)
					for i := range starts {
						starts[i] = launch()
					}
					for _, said := range starts {
						if err := <-said; !errors.Is(err, node.ErrCantStart) || !strings.Contains(err.Error(), tt.refused) {
							t.Errorf("while it hangs: %v, want %q", err, tt.refused)
						}
					}
				}
				if took := time.Since(began); took > lookLimit {
					t.Errorf("they took %v", took)
				}
				held.Store(nil)
				close(hang)
				synctest.Wait()
				if err := <-launch(); err != nil {
					t.Errorf("once it answers: %v", err)
				}
			})
		})
	}
}

// Which model a resume names: the one its conversation's last reply came from, whatever
// its agent was started with, and before any reply the one that was. Its card says to
// check it where agy can still end up on another.
func TestTheModelOfAResume(t *testing.T) {
	const slug, label = "gemini-pro-orchestrator", "Orchestrator (Carbon)"
	prompt := stepLine(0, linePrompt, "DONE", "go")
	big := func(line string) string { return strings.Repeat(line, scanBytes/len(line)+1) }
	went := func(status, by string) string { return stepLine(3, lineReply, status, "", "model", by) }
	for _, tt := range []struct {
		name, given, transcript, want string
		check                         bool
	}{
		{name: "none given", transcript: prompt + reply(1, "m1", 1), want: "m1"}, // as of a run of your own, taken over
		{name: "none given, changed since", transcript: reply(1, "m1", 1) + reply(3, "m2", 1), want: "m2"},
		{name: "none given, and no reply yet", transcript: prompt},
		{name: "none given, and no transcript"},
		{name: "no reply yet", given: "--model M", transcript: prompt, want: "M"},
		{name: "no transcript", given: "--model=M", want: "M"},
		{name: "the same", given: "--model m1", transcript: reply(1, "m1", 1), want: "m1"},
		{name: "the same, by its other name", given: "--model=M", transcript: reply(1, "m1", 1), want: "m1"},
		{name: "changed since", given: "--model m1", transcript: reply(1, "m1", 1) + reply(3, "m2", 1), want: "m2"},
		{name: "changed and back", given: "--model m1", transcript: reply(1, "m1", 1) + reply(3, "m2", 1) + reply(5, "m1", 1), want: "m1"},
		{name: "the last was canceled", transcript: reply(1, "m1", 1) + went("CANCELED", "m2"), want: "m2"},
		{name: "the last failed", transcript: reply(1, "m1", 1) + went("ERROR", "m2"), want: "m2"},
		{name: "before more than is read", given: "--model m1", transcript: reply(1, "m1", 1) + big(reply(3, "m2", 1)), want: "m2"},
		{name: "none in as much as is read", given: "--model m1", transcript: reply(1, "m1", 1) + big(prompt), check: true},

		{name: "of the effort given", given: "--effort low", transcript: reply(1, "m-low", 1), want: "m-low"},
		{name: "of another effort", given: "--model m-low --effort low", transcript: reply(1, "m-low", 1) + reply(3, "m-high", 1), want: "m-high", check: true},
		{name: "of another effort, in one word", given: "--effort=low", transcript: reply(1, "m-high", 1), want: "m-high", check: true},
		{name: "of an effort its name doesn't say", given: "--effort low", transcript: reply(1, "m", 1), want: "m", check: true},
		{name: "an effort, and no reply yet", given: "--model M --effort low", transcript: prompt, want: "M"},

		{name: "an Orchestrator", given: "--model " + slug, transcript: reply(1, "m1", 1), want: slug, check: true},
		{name: "an Orchestrator, by its other name", given: "--model=" + label, transcript: reply(1, "m1", 1) + reply(3, "m2", 1), want: label, check: true},
		{name: "an Orchestrator whose replies say so", given: "--model=" + label, transcript: reply(1, slug, 1), want: slug},
		{name: "an Orchestrator, with no reply yet", given: "--model=" + label, transcript: prompt, want: label},

		{name: "an option's name in the transcript", given: "--model m1", transcript: reply(1, "m1", 1) + reply(3, "--sandbox", 1), check: true},
		{name: "an option's name given, and no reply yet", given: "--model=--sandbox", transcript: prompt, check: true},
		{name: "an option's name given, and no transcript", given: "--model=-c", check: true},
		{name: "an option's name given, and a reply since", given: "--model=--sandbox", transcript: reply(1, "m1", 1), want: "m1"},
		{name: "an option's name given that would be named again", given: "--model=--orchestrator", transcript: reply(1, "m1", 1), check: true},
	} {
		inWorld(t, func(t *testing.T, w *world) {
			if tt.transcript != "" {
				w.transcript(convA, tt.transcript)
			}
			w.installed, _ = standIn(t)
			args := strings.SplitN(tt.given, " ", 4)
			if strings.Contains(tt.given, label) {
				args = []string{tt.given} // its name is of two words
			} else if tt.given == "" {
				args = nil
			}
			cmd, err := w.a.Launch(node.RunSpec{Resume: convA, Args: args})
			names, others := modelsIn(cmd.Argv)
			if err != nil || tt.want == "" && names != nil || tt.want != "" && !slices.Equal(names, []string{tt.want}) {
				t.Errorf("%s: %q, %v; want the model %q", tt.name, cmd.Argv, err, tt.want)
			}
			if _, given := modelsIn(args); !slices.Equal(others, append([]string{"/opt/agy", "--conversation", convA, "--no-server"}, given...)) {
				t.Errorf("%s: %q", tt.name, cmd.Argv)
			}
			if (cmd.Says == "check its model") != tt.check || !tt.check && cmd.Says != "" {
				t.Errorf("%s: its card says %q", tt.name, cmd.Says)
			}
			if strings.Contains(w.log.String(), "without naming a model") != (tt.check && tt.want == "") || strings.Contains(w.log.String(), convA) {
				t.Errorf("%s: logged %q", tt.name, w.log.String())
			}
		})
	}
}

// modelsIn are the models that args name, and the rest of args.
func modelsIn(args []string) (names, others []string) {
	for i := 0; i < len(args); i++ {
		name, ok := strings.CutPrefix(args[i], "--model=")
		if args[i] == "--model" {
			i++
			name, ok = args[i], true
		}
		if ok {
			names = append(names, name)
		} else {
			others = append(others, args[i])
		}
	}
	return names, others
}

// A transcript that can't be read says nothing of the model, so none is named.
func TestTheModelWhereTheTranscriptCantBeRead(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		w.installed, _ = standIn(t)
		w.transcript(convA, reply(1, "m1", 1))
		if err := os.Chmod(w.a.transcripts.transcriptPath(convA), 0); err != nil {
			t.Fatal(err)
		}
		for _, args := range [][]string{{"--model", "m1"}, nil} {
			cmd, err := w.a.Launch(node.RunSpec{Resume: convA, Args: args})
			if names, _ := modelsIn(cmd.Argv); err != nil || names != nil || cmd.Says != "check its model" {
				t.Errorf("%q: %q, its card says %q, %v", args, cmd.Argv, cmd.Says, err)
			}
		}
		if strings.Contains(w.log.String(), convA) {
			t.Errorf("logged %q", w.log.String())
		}
	})
}

// A resume differs from the run it takes over in the model alone: above all agy never
// asks you less than it did, nor more, whatever model is named and however it was given.
// A model by the name of an option is none.
func TestAResumeAsksWhatItsRunDid(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		w.installed, _ = standIn(t)
		w.transcript(convA, stepLine(0, linePrompt, "DONE", "go"))
		w.transcript(convB, reply(1, "m2", 1))
		w.transcript(convC, reply(1, "m2", 1))
		w.transcript(convD, reply(1, "--dangerously-skip-permissions", 1))
		if err := os.Chmod(w.a.transcripts.transcriptPath(convC), 0); err != nil {
			t.Fatal(err)
		}
		asks := [][]string{
			nil,
			{"--mode", "plan"},
			{"--mode=accept-edits"},
			{"--mode", "auto", "--mode", "plan"},
			{"--dangerously-skip-permissions"},
			{"--sandbox"},
			{"--settings", `{"toolPermission":"request-review","model":"m3"}`},
			{"--settings=/s.json"},
			{"--effort", "low"},
			{"--sandbox", "--mode=plan", "--settings", "/s.json", "--dangerously-skip-permissions", "--add-dir", "/more"},
		}
		for _, ask := range asks {
			for _, named := range [][]string{nil, {"--model", "m1"}, {"--model=m1"}, {"--model=--dangerously-skip-permissions"}, {"--model=--sandbox"}} {
				for _, args := range [][]string{slices.Concat(named, ask), slices.Concat(ask, named)} {
					if kept := Carried(args); !slices.Equal(kept, args) {
						t.Errorf("of %q attn keeps %q", args, kept)
					}
					for _, id := range []string{convA, convB, convC, convD} {
						cmd, err := w.a.Launch(node.RunSpec{Resume: id, Args: Carried(args)})
						names, others := modelsIn(cmd.Argv)
						if want := append([]string{"/opt/agy", "--conversation", id, "--no-server"}, ask...); err != nil || len(names) > 1 || !slices.Equal(others, want) {
							t.Errorf("a run with %q is resumed with %q, %v", args, cmd.Argv, err)
						}
						for _, arg := range cmd.Argv[min(4, len(cmd.Argv)):] {
							if strings.HasPrefix(arg, "-") && arg != "--model" && !slices.Contains(ask, arg) {
								t.Errorf("a run with %q is resumed with %s, which it wasn't given: %q", args, arg, cmd.Argv)
							}
						}
					}
				}
			}
		}
	})
}

// attn gives it no first message yet, and says so rather than start it
// without.
func TestLaunchWithAFirstMessage(t *testing.T) {
	a := New(Config{})
	want := "attn doesn't give " + a.Name() + " a first message yet"
	if _, err := a.Launch(node.RunSpec{Prompt: "fix the parser"}); !errors.Is(err, node.ErrCantStart) || !strings.Contains(err.Error(), want) {
		t.Errorf("%v, want %s", err, want)
	}
}
