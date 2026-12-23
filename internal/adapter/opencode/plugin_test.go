package opencode

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// tree maps every file and folder under root to its bytes.
func tree(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		if d.IsDir() {
			out[rel+"/"] = ""
			return nil
		}
		b, err := os.ReadFile(path)
		out[rel] = string(b)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func pluginFiles(t *testing.T, attn string) []PluginFile {
	t.Helper()
	files, err := PluginFiles(attn)
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// Install writes attn's plugin into its own folder in OpenCode's config,
// overwriting another attn's. Uninstall restores the config byte for byte,
// removing the folders install made but keeping OpenCode's config folder
// even if empty.
func TestInstallAndUninstallThePlugin(t *testing.T) {
	config := filepath.Join(t.TempDir(), "opencode")
	if err := os.MkdirAll(filepath.Join(config, "node_modules", "fake"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{"opencode.jsonc": `{"$schema":"https://example.invalid"}`, "node_modules/fake/index.js": "fake"} {
		if err := os.WriteFile(filepath.Join(config, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	before := tree(t, config)
	files := pluginFiles(t, "/opt/test/attn")

	if state, err := InspectPlugin(config, files); err != nil || state != PluginAbsent {
		t.Fatalf("before: %v, %v", state, err)
	}
	if changed, err := InstallPlugin(config, files); err != nil || !changed {
		t.Fatalf("install: %v, %v", changed, err)
	}
	for _, f := range files {
		b, err := os.ReadFile(filepath.Join(PluginDir(config), f.Name))
		if err != nil || !bytes.Equal(b, f.Data) {
			t.Errorf("%s: %v", f.Name, err)
		}
	}
	if state, err := InspectPlugin(config, files); err != nil || state != PluginCurrent {
		t.Errorf("installed: %v, %v", state, err)
	}
	if changed, err := InstallPlugin(config, files); err != nil || changed {
		t.Errorf("installed again: %v, %v", changed, err)
	}
	if state, err := InspectPlugin(config, pluginFiles(t, "/opt/other/attn")); err != nil || state != PluginOther {
		t.Errorf("against another attn's: %v, %v", state, err)
	}
	if changed, err := InstallPlugin(config, pluginFiles(t, "/opt/other/attn")); err != nil || !changed {
		t.Errorf("another attn's install over it: %v, %v", changed, err)
	}
	if entries, _ := os.ReadDir(PluginDir(config)); len(entries) != len(files)+1 {
		t.Errorf("the plugin's folder holds %d files, want its own and the note that attn made plugins/", len(entries))
	}

	if removed, err := UninstallPlugin(config); err != nil || !removed {
		t.Fatalf("uninstall: %v, %v", removed, err)
	}
	if after := tree(t, config); !mapsEqual(before, after) {
		t.Errorf("OpenCode's config after:\n%v\nwant\n%v", after, before)
	}
	if removed, err := UninstallPlugin(config); err != nil || removed {
		t.Errorf("uninstall again: %v, %v", removed, err)
	}
}

func mapsEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if w, ok := b[k]; !ok || w != v {
			return false
		}
	}
	return true
}

// Install refuses a folder of attn's plugin name holding anything attn
// didn't write; uninstall removes only attn's files from it. Other plugins
// are left alone either way.
func TestAForeignPluginFolder(t *testing.T) {
	config := t.TempDir()
	other := filepath.Join(config, "plugins", "theirs", "server.js")
	if err := os.MkdirAll(filepath.Dir(other), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(other, []byte("export default {}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(PluginDir(config), 0o755); err != nil {
		t.Fatal(err)
	}
	theirs := filepath.Join(PluginDir(config), "server.js")
	if err := os.WriteFile(theirs, []byte("// someone else's\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	before := tree(t, config)
	files := pluginFiles(t, "/opt/test/attn")
	if state, _ := InspectPlugin(config, files); state != PluginForeign {
		t.Errorf("state %v, want foreign", state)
	}
	if _, err := InstallPlugin(config, files); !errors.Is(err, ErrNotAttns) {
		t.Errorf("install over it: %v, want ErrNotAttns", err)
	}
	if removed, err := UninstallPlugin(config); err != nil || removed {
		t.Errorf("uninstall: %v, %v", removed, err)
	}
	if after := tree(t, config); !mapsEqual(before, after) {
		t.Errorf("the config changed:\n%v", after)
	}
}

// A plugins folder that existed before install is OpenCode's, so it stays
// after uninstall even if empty.
func TestUninstallKeepsAPluginsFolderItFound(t *testing.T) {
	config := t.TempDir()
	if err := os.Mkdir(filepath.Join(config, "plugins"), 0o755); err != nil {
		t.Fatal(err)
	}
	before := tree(t, config)
	if _, err := InstallPlugin(config, pluginFiles(t, "/opt/test/attn")); err != nil {
		t.Fatal(err)
	}
	if removed, err := UninstallPlugin(config); err != nil || !removed {
		t.Fatalf("uninstall: %v, %v", removed, err)
	}
	if after := tree(t, config); !mapsEqual(before, after) {
		t.Errorf("OpenCode's config after:\n%v\nwant\n%v", after, before)
	}
}

// Hidden files in attn's plugin folder are ignored: a Finder .DS_Store
// neither makes the folder foreign nor is removed, so its folders and the
// note that install made plugins/ stay. A leftover temp file of attn's from
// an interrupted install is removed. Without the .DS_Store, uninstall
// removes everything install made, plugins/ included.
func TestHiddenFilesInThePluginFolder(t *testing.T) {
	config := t.TempDir()
	before := tree(t, config)
	files := pluginFiles(t, "/opt/test/attn")
	if _, err := InstallPlugin(config, files); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{".DS_Store", ".attn-1234567"} {
		if err := os.WriteFile(filepath.Join(PluginDir(config), name), []byte("hidden"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if state, err := InspectPlugin(config, files); err != nil || state != PluginCurrent {
		t.Errorf("with hidden files: %v, %v", state, err)
	}
	if changed, err := InstallPlugin(config, files); err != nil || changed {
		t.Errorf("installed again: %v, %v", changed, err)
	}
	if removed, err := UninstallPlugin(config); err != nil || !removed {
		t.Fatalf("uninstall: %v, %v", removed, err)
	}
	want := map[string]string{"./": "", "plugins/": "", "plugins/attn/": "", "plugins/attn/.DS_Store": "hidden", "plugins/attn/" + madePlugins: ""}
	if after := tree(t, config); !mapsEqual(after, want) {
		t.Errorf("after uninstall: %v, want %v", after, want)
	}

	if err := os.Remove(filepath.Join(PluginDir(config), ".DS_Store")); err != nil {
		t.Fatal(err)
	}
	if removed, err := UninstallPlugin(config); err != nil || !removed {
		t.Fatalf("uninstall without the .DS_Store: %v, %v", removed, err)
	}
	if after := tree(t, config); !mapsEqual(after, before) {
		t.Errorf("OpenCode's config after:\n%v\nwant\n%v", after, before)
	}
}

// The plugin runs attn by its absolute path, embedded as a JSON string,
// and lists the events attn takes.
func TestPluginFiles(t *testing.T) {
	if _, err := PluginFiles("attn"); err == nil {
		t.Error("a relative attn was taken")
	}
	files := pluginFiles(t, `/opt/te"st/attn`)
	names := []string{files[0].Name, files[1].Name}
	if !slices.Equal(names, []string{"server.js", "tui.js"}) {
		t.Errorf("files %v", names)
	}
	for _, f := range files {
		s := string(f.Data)
		if !strings.HasPrefix(s, pluginMarker) || !strings.Contains(s, `const attn = "/opt/te\"st/attn"`) || strings.Contains(s, "{{") {
			t.Errorf("%s:\n%s", f.Name, s)
		}
	}
	if !strings.Contains(string(files[0].Data), `"permission.asked"`) || !strings.Contains(string(files[0].Data), "const beat = 10000") {
		t.Errorf("server.js lists no events or beat:\n%s", files[0].Data)
	}
}

// call is what each `attn hook opencode` a plugin ran was given: its
// arguments and standard input.
type call struct {
	args  string
	input string
}

// fakeAttn is an attn that records each call to its own file in dir.
func fakeAttn(t *testing.T, dir string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "attn")
	script := "#!/bin/sh\nf=$(mktemp \"" + dir + "/call.XXXXXX\")\n{ echo \"$*\"; cat; } > \"$f.tmp\" && mv \"$f.tmp\" \"$f.done\"\n"
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

// nodeBin is the node the plugin tests run under, or "" if none works
// here: not installed, or a version manager's shim that finds no node for
// the HOME it is given.
var nodeBin = sync.OnceValue(func() string {
	path, err := exec.LookPath("node")
	if err != nil || exec.Command(path, "--version").Run() != nil {
		return ""
	}
	return path
})

// runPlugin runs the named file of attn's plugin under node against
// fixture, with attn as the binary it calls, and returns the harness output.
func runPlugin(t *testing.T, mode, attn, fixture string) map[string]any {
	t.Helper()
	nodeBin := nodeBin()
	if nodeBin == "" {
		t.Skip("no node runs here")
	}
	dir := t.TempDir()
	for _, f := range pluginFiles(t, attn) {
		if err := os.WriteFile(filepath.Join(dir, f.Name), f.Data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	harnessPath, err := filepath.Abs("testdata/plugin-harness.mjs")
	if err != nil {
		t.Fatal(err)
	}
	fixturePath, err := filepath.Abs(fixture)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), nodeBin, harnessPath, mode, filepath.Join(dir, mode+".js"), fixturePath)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
	var printed map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(out), &printed); err != nil {
		t.Fatalf("the harness printed %q: %v", out, err)
	}
	return printed
}

// calls waits until the deadline for want calls to land in dir and
// returns them unordered.
func calls(t *testing.T, dir string, want int) []call {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		matches, err := filepath.Glob(filepath.Join(dir, "call.*.done"))
		if err != nil {
			t.Fatal(err)
		}
		if len(matches) >= want || time.Now().After(deadline) {
			out := make([]call, 0, len(matches))
			for _, m := range matches {
				b, err := os.ReadFile(m)
				if err != nil {
					t.Fatal(err)
				}
				args, input, _ := strings.Cut(string(b), "\n")
				out = append(out, call{args: args, input: input})
			}
			return out
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// The server plugin reports the server's start, then passes attn each
// event it takes as whole JSON on stdin, skipping statuses other than
// retry. Setup returns at once without waiting on any of it.
func TestTheServerPluginUnderNode(t *testing.T) {
	dir := t.TempDir()
	printed := runPlugin(t, "server", fakeAttn(t, dir), "testdata/events-2.1.0")
	if printed["id"] != "attn" || printed["returned"] != "function" || printed["took"].(float64) > 100 {
		t.Errorf("setup: %v", printed)
	}
	entries, err := os.ReadDir("testdata/events-2.1.0")
	if err != nil {
		t.Fatal(err)
	}
	want := len(entries) // every event but busy's status, and the server's start
	got := calls(t, dir, want)
	if len(got) != want {
		t.Fatalf("%d calls, want %d: %+v", len(got), want, got)
	}
	var kinds []string
	events := map[string]bool{}
	for _, c := range got {
		kinds = append(kinds, c.args)
		if c.args != "hook opencode event" {
			continue
		}
		var e struct {
			Type string `json:"type"`
			Data struct {
				Status struct {
					Type string `json:"type"`
				} `json:"status"`
			} `json:"data"`
		}
		if err := json.Unmarshal([]byte(c.input), &e); err != nil {
			t.Errorf("an event's input %q: %v", c.input, err)
		}
		events[e.Type+"/"+e.Data.Status.Type] = true
	}
	slices.Sort(kinds)
	if kinds[len(kinds)-1] != "hook opencode server" || slices.Index(kinds, "hook opencode server") != len(kinds)-1 {
		t.Errorf("kinds %v, want one server's start and the rest events", kinds)
	}
	if events["session.status/busy"] || !events["session.status/retry"] || !events["form.created/"] {
		t.Errorf("events passed: %v", events)
	}
}

// The TUI plugin reports its tabs on start (no titles) and its closing on
// cleanup, each with the TUI's pid; setup returns at once.
func TestTheTUIPluginUnderNode(t *testing.T) {
	dir := t.TempDir()
	printed := runPlugin(t, "tui", fakeAttn(t, dir), "testdata/tabs-2.1.0.json")
	if printed["returned"] != "function" || printed["took"].(float64) > 100 {
		t.Errorf("setup: %v", printed)
	}
	got := calls(t, dir, 2)
	if len(got) != 2 {
		t.Fatalf("%d calls: %+v", len(got), got)
	}
	reports := make([]map[string]any, 0, len(got))
	for _, c := range got {
		if c.args != "hook opencode tabs" {
			t.Errorf("args %q", c.args)
		}
		if strings.Contains(c.input, "PLANTED") {
			t.Errorf("a title went to attn: %s", c.input)
		}
		var r map[string]any
		if err := json.Unmarshal([]byte(c.input), &r); err != nil {
			t.Fatal(err)
		}
		reports = append(reports, r)
	}
	slices.SortFunc(reports, func(a, b map[string]any) int {
		_, ac := a["closing"]
		_, bc := b["closing"]
		switch {
		case ac == bc:
			return 0
		case ac:
			return 1
		}
		return -1
	})
	first, closing := reports[0], reports[1]
	if first["screen"] != "ses_fakechild0005" || first["version"] != "2.1.0" || len(first["tabs"].([]any)) != 3 || first["pid"] != printed["pid"] {
		t.Errorf("first report: %v; the TUI's pid %v", first, printed["pid"])
	}
	if on, _ := closing["closing"].(bool); !on || len(closing["tabs"].([]any)) != 0 || closing["pid"] != printed["pid"] {
		t.Errorf("closing report: %v; the TUI's pid %v", closing, printed["pid"])
	}
}

// The TUI plugin reports each tab's model, plus its context window only if
// the TUI already loaded the folder's models; it never makes the TUI load
// them, and reports nothing for a session it hasn't loaded.
func TestTheTUIPluginReportsWindows(t *testing.T) {
	dir := t.TempDir()
	printed := runPlugin(t, "tui", fakeAttn(t, dir), "testdata/tabs-2.1.2.json")
	if synced, _ := printed["synced"].([]any); len(synced) != 0 {
		t.Errorf("it asked the TUI to sync %v", synced)
	}
	var first struct {
		Tabs []struct {
			SessionID string `json:"sessionID"`
			Model     string `json:"model"`
			Window    int64  `json:"window"`
		} `json:"tabs"`
		Closing bool `json:"closing"`
	}
	for _, c := range calls(t, dir, 2) {
		if strings.Contains(c.input, "PLANTED") {
			t.Errorf("a title or a model's name went to attn: %s", c.input)
		}
		if err := json.Unmarshal([]byte(c.input), &first); err != nil {
			t.Fatal(err)
		}
		if !first.Closing {
			break
		}
	}
	got := map[string]string{}
	for _, tab := range first.Tabs {
		got[tab.SessionID] = fmt.Sprintf("%s %d", tab.Model, tab.Window)
	}
	want := map[string]string{"ses_fakeroot0001": "opencode/fake-model-1 200000", "ses_fakedone0002": "opencode/fake-model-2 0", "ses_fakefail0004": " 0"}
	if !maps.Equal(got, want) {
		t.Errorf("tabs %v, want %v", got, want)
	}
	e, ok := ReadTabs([]byte(`{"tabs":[{"sessionID":"ses_a","model":"opencode/fake-model-1","window":200000},{"sessionID":"ses_b","model":"x\u001b[31m","window":-1},
		{"sessionID":"ses_c","window":1000000000}]}`), time.Now())
	if !ok || e.Tabs[0].Model != "opencode/fake-model-1" || e.Tabs[0].Window != 200000 || e.Tabs[1].Model != "x[31m" || e.Tabs[1].Window != 0 || e.Tabs[2].Window != 0 {
		t.Errorf("attn hook opencode tabs kept %+v", e.Tabs)
	}
}

// A missing attn binary is harmless: the plugins swallow the failure.
func TestThePluginsWithNoAttn(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "no-attn")
	if printed := runPlugin(t, "server", missing, "testdata/events-2.1.0"); printed["returned"] != "function" {
		t.Errorf("server: %v", printed)
	}
	if printed := runPlugin(t, "tui", missing, "testdata/tabs-2.1.0.json"); printed["returned"] != "function" {
		t.Errorf("tui: %v", printed)
	}
}

// OpenCode's own config folder stays after uninstall, even if empty.
func TestUninstallKeepsAnEmptyConfigFolder(t *testing.T) {
	config := filepath.Join(t.TempDir(), "opencode")
	if err := os.MkdirAll(config, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := InstallPlugin(config, pluginFiles(t, "/opt/test/attn")); err != nil {
		t.Fatal(err)
	}
	if removed, err := UninstallPlugin(config); err != nil || !removed {
		t.Fatalf("uninstall: %v, %v", removed, err)
	}
	if entries, err := os.ReadDir(config); err != nil || len(entries) != 0 {
		t.Errorf("OpenCode's config folder: %v, %v; want it kept, empty", entries, err)
	}
}

// tuiFixture writes a TUI fixture for the plugin harness: the tabs of
// tabs-2.1.0.json with what extra sets.
func tuiFixture(t *testing.T, extra map[string]any) string {
	t.Helper()
	b, err := os.ReadFile("testdata/tabs-2.1.0.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture map[string]any
	if err := json.Unmarshal(b, &fixture); err != nil {
		t.Fatal(err)
	}
	maps.Copy(fixture, extra)
	if b, err = json.Marshal(fixture); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "tabs.json")
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// tuiReports runs the TUI plugin against fixture and returns its reports
// but the closing one, oldest first.
func tuiReports(t *testing.T, fixture string, want int) []map[string]any {
	t.Helper()
	dir := t.TempDir()
	runPlugin(t, "tui", fakeAttn(t, dir), fixture)
	var reports []map[string]any
	for _, c := range calls(t, dir, want) {
		var r map[string]any
		if err := json.Unmarshal([]byte(c.input), &r); err != nil {
			t.Fatal(err)
		}
		if closing, _ := r["closing"].(bool); !closing {
			reports = append(reports, r)
		}
	}
	slices.SortFunc(reports, func(a, b map[string]any) int { return cmp.Compare(len(fmt.Sprint(a)), len(fmt.Sprint(b))) })
	return reports
}

// With the TUI's tabs off, the plugin reports the session on its screen as
// its one tab, never the folder's saved tabs OpenCode still lists.
func TestTheTUIPluginWithTabsOff(t *testing.T) {
	reports := tuiReports(t, tuiFixture(t, map[string]any{"tabsEnabled": false}), 2)
	if len(reports) != 1 {
		t.Fatalf("reports %v", reports)
	}
	tabs, _ := reports[0]["tabs"].([]any)
	if len(tabs) != 1 || tabs[0].(map[string]any)["sessionID"] != "ses_fakechild0005" || reports[0]["screen"] != "ses_fakechild0005" {
		t.Errorf("tabs off: %v", reports[0])
	}
	if _, ok := reports[0]["waiting"]; ok {
		t.Errorf("on a session's screen, it waits on nothing: %v", reports[0])
	}
	home := tuiReports(t, tuiFixture(t, map[string]any{"tabsEnabled": false, "route": map[string]any{"type": "home"}}), 2)
	if tabs, _ := home[0]["tabs"].([]any); len(home) != 1 || len(tabs) != 0 {
		t.Errorf("tabs off on the home screen: %v", home)
	}
}

// On its home screen, a TUI started with --session, in any of its forms,
// says it waits to begin that session in its folder, once OpenCode has
// told it the folder.
func TestTheTUIPluginWaiting(t *testing.T) {
	for _, argv := range [][]string{
		{"/opt/homebrew/bin/opencode", "--session", minted},
		{"/opt/homebrew/bin/opencode", "--auto", "--session=" + minted},
		{"/opt/homebrew/bin/opencode", "-s", minted, "--auto"},
	} {
		t.Run(strings.Join(argv[1:], " "), func(t *testing.T) {
			t.Parallel()
			// The plugin looks every second: the folder comes between its first
			// look and its second.
			fixture := tuiFixture(t, map[string]any{
				"tabsEnabled": false, "route": map[string]any{"type": "home"}, "argv": argv,
				"location": map[string]any{"directory": "/private/tmp/proj-w"}, "locationAfter": 300, "wait": 1300,
			})
			reports := tuiReports(t, fixture, 3)
			if len(reports) != 2 {
				t.Fatalf("reports %v", reports)
			}
			if _, ok := reports[0]["waiting"]; ok {
				t.Errorf("waiting before OpenCode told the folder: %v", reports[0])
			}
			w, _ := reports[1]["waiting"].(map[string]any)
			if w["session"] != minted || w["folder"] != "/private/tmp/proj-w" {
				t.Errorf("waiting %v", reports[1])
			}
		})
	}
	// Started on no session, it waits on none.
	fixture := tuiFixture(t, map[string]any{"route": map[string]any{"type": "home"}, "argv": []string{"opencode"}, "location": map[string]any{"directory": "/private/tmp/proj-w"}})
	if reports := tuiReports(t, fixture, 2); len(reports) != 1 || reports[0]["waiting"] != nil {
		t.Errorf("no --session: %v", reports)
	}
}
