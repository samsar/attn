package chief

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
)

// fakeHarness is a harness that hosts desks (unless noDesk), its recipe
// built from the request plus extra arguments after its own. refuse is
// what Desk returns instead; it records the last request and counts
// calls.
type fakeHarness struct {
	refuse error
	asked  harness.DeskSpec
	asks   int
	extra  []string
}

func (*fakeHarness) ID() string   { return "claude" }
func (*fakeHarness) Name() string { return "Claude Code" }
func (*fakeHarness) Observe(context.Context) (harness.Observation, error) {
	return harness.Observation{}, nil
}
func (*fakeHarness) Launch(node.RunSpec) (harness.Command, error) { return harness.Command{}, nil }
func (*fakeHarness) Matches([]string) bool                        { return false }

func (f *fakeHarness) Desk(spec harness.DeskSpec) (harness.DeskRecipe, error) {
	f.asked = spec
	f.asks++
	if f.refuse != nil {
		return harness.DeskRecipe{}, f.refuse
	}
	return harness.DeskRecipe{
		Args: append([]string{"--desk", spec.Config}, f.extra...),
		Env:  append(slices.Clone(spec.Env), "DESK=1"),
		Files: []harness.DeskFile{
			{Name: "system-prompt.md", Data: []byte(spec.Prompt)},
			{Name: "mcp.json", Data: []byte(strings.Join(spec.MCP.Argv, " ") + " " + strings.Join(spec.MCP.Env, " "))},
		},
	}, nil
}

// noDesk is a harness that can't host a desk.
type noDesk struct{}

func (noDesk) ID() string   { return "claude" }
func (noDesk) Name() string { return "Pi" }
func (noDesk) Observe(context.Context) (harness.Observation, error) {
	return harness.Observation{}, nil
}
func (noDesk) Launch(node.RunSpec) (harness.Command, error) { return harness.Command{}, nil }
func (noDesk) Matches([]string) bool                        { return false }

// onlyErrands is a harness that runs errands and can't host a desk.
type onlyErrands struct{ noDesk }

func (onlyErrands) ID() string                            { return "codex" }
func (onlyErrands) Name() string                          { return "Codex" }
func (onlyErrands) CanRunErrands() error                  { return nil }
func (onlyErrands) ErrandModel(harness.ErrandSize) string { return "" }
func (onlyErrands) Errand(context.Context, harness.ErrandSpec) (harness.ErrandResult, error) {
	return harness.ErrandResult{}, nil
}

// testDesk returns a desk on h in a test home, with its setting set.
func testDesk(t *testing.T, h harness.Harness, set model.ChiefSetting) (*Desk, home.Home) {
	t.Helper()
	hm := home.Home{Path: t.TempDir()}
	d := New(Options{
		Home: hm, Attn: "/opt/attn/bin/attn",
		Harness: func(id string) (harness.Harness, bool) {
			if h == nil || id != "claude" {
				return nil, false
			}
			return h, true
		},
		Setting: func() model.ChiefSetting { return set },
	})
	return d, hm
}

func modeOf(t *testing.T, path string) fs.FileMode {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Mode().Perm()
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// Prepare creates the home and its private configuration outside it, and
// starts the desk there with the harness's recipe, in the requester's
// environment with this home's ATTN_HOME.
func TestPrepare(t *testing.T) {
	h := &fakeHarness{}
	d, hm := testDesk(t, h, model.ChiefSetting{})
	spec, err := d.Prepare([]string{"HOME=/Users/test", "ATTN_HOME=/elsewhere"}, "r-0000000000a1", "")
	if err != nil {
		t.Fatal(err)
	}
	homeDir, config := filepath.Join(hm.Path, "chief"), filepath.Join(hm.Path, "chief-config", "claude")
	want := node.RunSpec{
		Harness: "claude", Dir: homeDir, Args: []string{"--desk", config},
		Env: []string{"HOME=/Users/test", "ATTN_HOME=" + hm.Path, "DESK=1"},
	}
	if spec.Harness != want.Harness || spec.Dir != want.Dir || !slices.Equal(spec.Args, want.Args) || !slices.Equal(spec.Env, want.Env) {
		t.Errorf("spec %+v\nwant %+v", spec, want)
	}
	if d.Home() != homeDir || d.Config() != config || d.Harness() != "claude" {
		t.Errorf("home %q, config %q, harness %q", d.Home(), d.Config(), d.Harness())
	}
	if h.asked.Home != homeDir || h.asked.Config != config {
		t.Errorf("asked for home %q, config %q", h.asked.Home, h.asked.Config)
	}
	if mcp := h.asked.MCP; !slices.Equal(mcp.Argv, []string{"/opt/attn/bin/attn", "mcp", "--as", "chief"}) || !slices.Equal(mcp.Env, []string{"ATTN_HOME=" + hm.Path}) {
		t.Errorf("attn mcp %+v", mcp)
	}
	for _, dir := range []string{homeDir, filepath.Join(homeDir, ".claude", "skills"), filepath.Join(homeDir, ".claude", "workflows"), filepath.Join(hm.Path, "chief-config"), config} {
		if m := modeOf(t, dir); m != 0o700 {
			t.Errorf("%s: mode %v, want 0700", dir, m)
		}
	}
	for _, file := range []string{filepath.Join(homeDir, "prompt.md"), filepath.Join(homeDir, "prompt.local.md"), filepath.Join(config, "system-prompt.md"), filepath.Join(config, "mcp.json")} {
		if m := modeOf(t, file); m != 0o600 {
			t.Errorf("%s: mode %v, want 0600", file, m)
		}
	}
	if got := readFile(t, filepath.Join(homeDir, "prompt.md")); got != prompt {
		t.Errorf("prompt.md isn't attn's prompt:\n%s", got)
	}
	if got := readFile(t, filepath.Join(homeDir, "prompt.local.md")); got != "" {
		t.Errorf("prompt.local.md begins %q, want empty", got)
	}
	if got := readFile(t, filepath.Join(config, "system-prompt.md")); got != prompt {
		t.Errorf("the system prompt isn't attn's alone:\n%s", got)
	}
	entries, err := os.ReadDir(config)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 3 {
		t.Errorf("the config folder holds %d entries, want its 2 files and started.json, nothing left over", len(entries))
	}
}

// attn never writes the user's prompt: it follows attn's in the system
// prompt, and a start rewrites only attn's, even if the user changed it.
func TestPrepareKeepsYourPrompt(t *testing.T) {
	d, hm := testDesk(t, &fakeHarness{}, model.ChiefSetting{})
	homeDir := filepath.Join(hm.Path, "chief")
	if _, err := d.Prepare(nil, "r-0000000000a1", ""); err != nil {
		t.Fatal(err)
	}
	local := filepath.Join(homeDir, "prompt.local.md")
	if err := os.WriteFile(local, []byte("\nCall me Alex.\n\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(homeDir, "prompt.md"), []byte("tampered"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Prepare(nil, "r-0000000000a1", ""); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, local); got != "\nCall me Alex.\n\n" {
		t.Errorf("prompt.local.md was written: %q", got)
	}
	if got := readFile(t, filepath.Join(homeDir, "prompt.md")); got != prompt {
		t.Errorf("prompt.md wasn't written again: %q", got)
	}
	if m := modeOf(t, filepath.Join(homeDir, "prompt.md")); m != 0o600 {
		t.Errorf("prompt.md mode %v, want 0600", m)
	}
	want := strings.TrimRight(prompt, "\n") + "\n\nCall me Alex.\n"
	if got := readFile(t, filepath.Join(hm.Path, "chief-config", "claude", "system-prompt.md")); got != want {
		t.Errorf("system prompt ends %q, want attn's then yours", got[max(0, len(got)-40):])
	}
}

// A home made more permissive is made private again.
func TestPrepareTightensTheHome(t *testing.T) {
	d, hm := testDesk(t, &fakeHarness{}, model.ChiefSetting{})
	homeDir := filepath.Join(hm.Path, "chief")
	if err := os.MkdirAll(homeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(homeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Prepare(nil, "r-0000000000a1", ""); err != nil {
		t.Fatal(err)
	}
	if m := modeOf(t, homeDir); m != 0o700 {
		t.Errorf("home mode %v, want 0700", m)
	}
}

// When attn won't start the desk it says why and writes no configuration;
// a harness that isn't installed is the node's can't-start.
func TestPrepareRefuses(t *testing.T) {
	for _, tt := range []struct {
		name string
		h    harness.Harness
		set  model.ChiefSetting
		attn string
		why  string
	}{
		{name: "chief: off", h: &fakeHarness{}, set: model.ChiefSetting{Off: true}, why: "config.yaml says chief: off"},
		{name: "another harness", h: &fakeHarness{}, set: model.ChiefSetting{Harness: "opencode"}, why: "attn doesn't run OpenCode"},
		{name: "a harness of no adapter", h: &fakeHarness{}, set: model.ChiefSetting{Harness: "pi"}, why: `attn has no harness "pi"`},
		{name: "a harness without a desk", h: noDesk{}, why: "Pi can't host the chief"},
		{name: "a harness too old", h: &fakeHarness{refuse: &harness.NoDesk{Reason: "the chief needs Claude Code 2.1.304 or later"}},
			why: "the chief needs Claude Code 2.1.304 or later"},
		{name: "attn's path unknown", h: &fakeHarness{}, attn: "attn", why: "attn can't tell its own path"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			d, hm := testDesk(t, tt.h, tt.set)
			if tt.attn != "" {
				d.opts.Attn = tt.attn
			}
			_, err := d.Prepare(nil, "r-0000000000a1", "")
			r, ok := errors.AsType[*Refusal](err)
			if !ok || !strings.Contains(r.Reason, tt.why) {
				t.Fatalf("err %v, want a refusal saying %q", err, tt.why)
			}
			if got := d.CantStart(); got != r.Reason {
				t.Errorf("CantStart %q, want %q", got, r.Reason)
			}
			if _, err := os.Stat(filepath.Join(hm.Path, "chief-config")); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("a refused desk wrote its configuration: %v", err)
			}
		})
	}
	d, _ := testDesk(t, &fakeHarness{refuse: node.ErrCantStart}, model.ChiefSetting{})
	if _, err := d.Prepare(nil, "r-0000000000a1", ""); !errors.Is(err, node.ErrCantStart) {
		t.Errorf("no claude: err %v, want ErrCantStart", err)
	}
}

// The desk runs on chief: harness:, else harnesses: default: (passed in
// by the daemon), else attn's default. A default the node doesn't run is
// reported as a run would report it, and a chief: harness: it doesn't run
// names the one that hosts the chief.
func TestTheDesksHarness(t *testing.T) {
	for _, tt := range []struct {
		set, def, want, why string
	}{
		{want: "claude"},
		{def: "claude", want: "claude"},
		{def: "other", want: "other", why: `attn doesn't run "other" here, the harness it starts agents on, so it starts no chief: it runs claude`},
		{set: "claude", def: "other", want: "claude"},
		{set: "opencode", def: "claude", want: "opencode",
			why: "attn doesn't run OpenCode (chief: harness: in config.yaml), so it starts no chief there: take chief: harness: out, or set it to claude, the one harness that hosts the chief yet"},
		{set: "pi", def: "claude", want: "pi",
			why: `attn has no harness "pi" (chief: harness: in config.yaml), so it starts no chief: take chief: harness: out, or set it to claude, the one harness that hosts the chief yet`},
	} {
		d, _ := testDesk(t, &fakeHarness{}, model.ChiefSetting{Harness: tt.set})
		d.opts.DefaultHarness = tt.def
		if got, why := d.Harness(), d.CantStart(); got != tt.want || why != tt.why {
			t.Errorf("chief: harness: %q, default %q: on %q, %q; want %q, %q", tt.set, tt.def, got, why, tt.want, tt.why)
		}
	}
}

// Codex runs the errands and not the desk, which says so; off in config.yaml it
// runs neither, and each says what to do.
func TestTheChiefOnCodex(t *testing.T) {
	const (
		noDesk = "the chief's desk can't run on Codex yet, only its errands: chief: harness: in config.yaml says where both run, so for the desk set it to claude, the one harness that hosts the chief yet"
		offAs  = "attn doesn't run Codex (chief: harness: in config.yaml), so it starts no chief there: take chief: harness: out, or set it to claude, the one harness that hosts the chief yet"
		off    = "attn doesn't run Codex, the harness the chief runs on, so it runs no errands: harnesses: codex: enabled: true in config.yaml turns it on, at the next attn daemon restart"
	)
	for _, tt := range []struct {
		name          string
		set, def      string
		on            bool
		desk, errands string
	}{
		{"by chief: harness:", "codex", "claude", true, noDesk, ""},
		{"by harnesses: default:", "", "codex", true, noDesk, ""},
		{"off", "codex", "claude", false, offAs, off},
	} {
		t.Run(tt.name, func(t *testing.T) {
			d := New(Options{
				Home: homeIn(t), Attn: "/opt/attn/bin/attn", DefaultHarness: tt.def,
				Setting: func() model.ChiefSetting {
					return model.ChiefSetting{Harness: tt.set, Errands: model.ErrandKinds{Cards: true}}
				},
				Harness: func(id string) (harness.Harness, bool) {
					switch {
					case id == "claude":
						return &fakeHarness{}, true
					case id == "codex" && tt.on:
						return onlyErrands{}, true
					}
					return nil, false
				},
			})
			if got := d.CantStart(); got != tt.desk {
				t.Errorf("the desk: %q, want %q", got, tt.desk)
			}
			run, err := d.errandsOf()
			if tt.errands != "" && (err == nil || err.Error() != tt.errands) || tt.errands == "" && run != (onlyErrands{}) {
				t.Errorf("the errands: %v, %v; want %q", run, err, tt.errands)
			}
		})
	}
}

// On a harness that has no errands, turned on or off, attn doesn't say that
// turning it on would bring them, but which harnesses have some.
func TestNoErrandsOnTheHarness(t *testing.T) {
	const words = "attn runs no errands of the chief's on %s: chief: harness: in config.yaml says where they run, so for errands set it to %s"
	for _, tt := range []struct {
		name, id string
		runs     map[string]harness.Harness
		want     string
	}{
		{"off", "opencode", map[string]harness.Harness{"claude": newErrandHarness()}, fmt.Sprintf(words, "OpenCode", "claude")},
		{"another, off", "antigravity", map[string]harness.Harness{"claude": newErrandHarness(), "codex": onlyErrands{}}, fmt.Sprintf(words, "Antigravity", "claude or codex")},
		{"on", "opencode", map[string]harness.Harness{"claude": newErrandHarness(), "opencode": noDesk{}}, fmt.Sprintf(words, noDesk{}.Name(), "claude")},
		{"and nothing else", "opencode", map[string]harness.Harness{"opencode": noDesk{}}, fmt.Sprintf(words, noDesk{}.Name(), "a harness that runs them, which none attn runs does")},
		{"unknown", "nobodys", nil, `attn doesn't run "nobodys" here, the harness the chief runs on, so it runs no errands`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			d := New(Options{
				Setting: func() model.ChiefSetting { return model.ChiefSetting{Harness: tt.id, Errands: model.AllErrands} },
				Harness: func(id string) (harness.Harness, bool) {
					h, ok := tt.runs[id]
					return h, ok
				},
			})
			if run, err := d.errandsOf(); run != nil || err == nil || err.Error() != tt.want {
				t.Errorf("%v, %v; want %q", run, err, tt.want)
			}
		})
	}
}

// When it can start, CantStart says nothing and asks for the recipe
// without writing.
func TestCantStartWritesNothing(t *testing.T) {
	d, hm := testDesk(t, &fakeHarness{}, model.ChiefSetting{Harness: "claude"})
	if why := d.CantStart(); why != "" {
		t.Errorf("CantStart %q", why)
	}
	if entries, err := os.ReadDir(hm.Path); err != nil || len(entries) != 0 {
		t.Errorf("CantStart wrote %v (%v)", entries, err)
	}
}

// A forget's words leave the last desk's prompt whatever config.yaml names
// now. With a harness named that can't host the desk, the folder of the one
// that wrote the prompt is written again with that one's recipe; where that
// one can't write it either (too old now, or attn no longer runs it),
// memory's part is taken out of the prompt there, attn's and yours kept,
// and the error says so. A folder holding no prompt is left as it is.
func TestWriteMemoryWhereTheHarnessCantHost(t *testing.T) {
	claude := &fakeHarness{}
	hosts := map[string]harness.Harness{"claude": claude, "pi": noDesk{}}
	set := model.ChiefSetting{}
	hm := home.Home{Path: t.TempDir()}
	d := New(Options{
		Home: hm, Attn: "/opt/attn/bin/attn",
		Harness: func(id string) (harness.Harness, bool) {
			h, ok := hosts[id]
			return h, ok
		},
		Setting: func() model.ChiefSetting { return set },
	})
	before := memoryHeading + "\nyou #0 · zebracorn is the codename\nyou #1 · ship on tuesday\n"
	after := memoryHeading + "\nyou #1 · ship on tuesday\n"
	if _, err := d.Prepare(nil, "r-0000000000a1", before); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hm.Path, "chief", "prompt.local.md"), []byte("Call me Alex.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	system := systemPrompt(prompt, []byte("Call me Alex.\n"))
	config := filepath.Join(hm.Path, "chief-config", "claude")
	file := filepath.Join(config, "system-prompt.md")
	if got := readFile(t, file); !strings.Contains(got, "zebracorn") {
		t.Fatalf("the desk's prompt before:\n%s", got)
	}
	errands := filepath.Join(hm.Path, "chief-config", "pi")
	if err := os.MkdirAll(errands, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(errands, "card-errand.md"), []byte("an errand's prompt\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	set = model.ChiefSetting{Harness: "pi"}
	if d.CantStart() == "" {
		t.Fatal("pi hosts the desk")
	}
	if err := d.WriteMemory(after); err != nil {
		t.Errorf("a forget with pi named: %v", err)
	}
	if got := readFile(t, file); got != withMemory(system, after) {
		t.Errorf("the prompt after a forget with pi named:\n%s", got)
	}
	if got := readFile(t, filepath.Join(errands, "card-errand.md")); got != "an errand's prompt\n" {
		t.Errorf("pi's errand prompt: %q", got)
	}
	if _, err := os.Stat(filepath.Join(errands, "system-prompt.md")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a desk's prompt written where none was: %v", err)
	}

	without := strings.TrimRight(system, "\n") + "\n"
	for _, tt := range []struct {
		name   string
		unhost func()
		why    string
	}{
		{"claude too old now", func() { claude.refuse = &harness.NoDesk{Reason: "the chief needs Claude Code 2.1.304 or later"} },
			"the chief needs Claude Code 2.1.304 or later"},
		{"claude no longer run", func() { delete(hosts, "claude") }, `attn doesn't run "claude" here`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if err := os.WriteFile(file, []byte(withMemory(system, before)), 0o600); err != nil {
				t.Fatal(err)
			}
			tt.unhost()
			err := d.WriteMemory(after)
			if err == nil || !strings.Contains(err.Error(), "took memory out of the desk's prompt in "+config) || !strings.Contains(err.Error(), tt.why) {
				t.Errorf("err %v, want memory taken out because %q", err, tt.why)
			}
			if got := readFile(t, file); got != without {
				t.Errorf("the prompt after a forget its harness can't write:\n%s", got)
			}
			if m := modeOf(t, file); m != 0o600 {
				t.Errorf("the prompt's mode %v, want 0600", m)
			}
			if got := readFile(t, filepath.Join(config, "mcp.json")); !strings.Contains(got, "/opt/attn/bin/attn mcp") {
				t.Errorf("mcp.json: %q", got)
			}
		})
	}
}

// The prompt names every harness whose agents the chief is to know of.
func TestThePromptNamesEveryHarness(t *testing.T) {
	for _, h := range model.Harnesses {
		if !strings.Contains(prompt, h.Word) {
			t.Errorf("the prompt doesn't name %s", h.Word)
		}
	}
}
