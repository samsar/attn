package claude

import (
	"bytes"
	"encoding/json"
	"errors"
	stdflag "flag"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/node"
)

// The package has an arity named flag, so the standard library's package
// is imported under another name.
var update = stdflag.Bool("update", false, "rewrite the golden files in testdata")

// deskSpec returns a desk spec for the chief's home in a test home.
func deskSpec(env ...string) harness.DeskSpec {
	return harness.DeskSpec{
		Home:   "/Users/test/.attn/chief",
		Config: "/Users/test/.attn/chief-config/claude",
		Prompt: "# You are the chief of staff\n",
		MCP:    harness.Command{Argv: []string{"/opt/attn/bin/attn", "mcp", "--as", "chief"}, Env: []string{"ATTN_HOME=/Users/test/.attn"}},
		Ask:    []string{"memory_forget"},
		Env:    env,
	}
}

// The desk's settings ask the person before each call of the tools the
// spec names, as Claude names attn mcp's tools, and of no other.
func TestDeskAsksForTheGivenTools(t *testing.T) {
	for _, c := range []struct {
		ask  []string
		want string
	}{
		{nil, `"ask": []`},
		{[]string{"memory_forget", "write_card"}, `"ask": [
      "mcp__attn__memory_forget",
      "mcp__attn__write_card"
    ]`},
	} {
		spec := deskSpec()
		spec.Ask = c.ask
		r, err := DeskRecipe(spec, "")
		if err != nil {
			t.Fatal(err)
		}
		if set := r.Files[2].Data; !bytes.Contains(set, []byte(c.want)) {
			t.Errorf("asking %q, the settings:\n%s\nwant %s", c.ask, set, c.want)
		}
	}
}

// The desk's arguments on Claude 2.1.304, each as Claude's options table
// declares it, including --system-prompt-file, hidden from --help, and
// --system-prompt-snapshot off, which a resume carries so a resumed desk
// takes its prompt anew.
func TestDeskArgsAreClaude2_1_304s(t *testing.T) {
	r, err := DeskRecipe(deskSpec(), "")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"--restricted",
		"--tools", "Read,Edit,Write,Glob,Grep,NotebookEdit,Skill,AskUserQuestion,WebSearch",
		"--strict-mcp-config", "--mcp-config", "/Users/test/.attn/chief-config/claude/mcp.json",
		"--settings", "/Users/test/.attn/chief-config/claude/settings.json",
		"--system-prompt-file", "/Users/test/.attn/chief-config/claude/system-prompt.md",
		"--system-prompt-snapshot", "off",
		"--name", "chief",
	}
	if !slices.Equal(r.Args, want) {
		t.Errorf("args %q\nwant %q", r.Args, want)
	}
	if !slices.Contains(r.Args, "--system-prompt-file") {
		t.Error("the recipe lost --system-prompt-file, hidden from 2.1.304's --help")
	}
	// A resume of the desk's conversation carries every argument.
	if got := ResumeArgs(r.Args); !slices.Equal(got, r.Args) {
		t.Errorf("a resume carries %q of the recipe %q", got, r.Args)
	}
	cmd, err := adapterWith(t, nil).Launch(node.RunSpec{Args: r.Args, Env: r.Env, Resume: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	if want := append([]string{"/opt/test/claude", "--resume", "s1"}, r.Args...); !slices.Equal(cmd.Argv, want) {
		t.Errorf("a resume runs %q, want %q", cmd.Argv, want)
	}
}

// The desk's files: its prompt as given, attn mcp alone by absolute path
// and home, and settings with attn's hooks and nothing of the user's.
func TestDeskFiles(t *testing.T) {
	r, err := DeskRecipe(deskSpec(), "")
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(r.Files))
	for _, f := range r.Files {
		names = append(names, f.Name)
		switch f.Name {
		case "system-prompt.md":
			if string(f.Data) != "# You are the chief of staff\n" {
				t.Errorf("system prompt %q", f.Data)
			}
		default:
			checkDeskGolden(t, f.Name, f.Data)
		}
	}
	if want := []string{"system-prompt.md", "mcp.json", "settings.json"}; !slices.Equal(names, want) {
		t.Errorf("files %q, want %q", names, want)
	}
	set := r.Files[2].Data
	report, err := InspectSettings(set)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Events) != len(Hooks) || report.Disabled {
		t.Errorf("the desk's settings run attn's hooks on %d events (disabled %t), want all %d", len(report.Events), report.Disabled, len(Hooks))
	}
}

// The user's tui setting reaches the desk, which --restricted keeps from
// reading their settings, so the chief scrolls as their other sessions do;
// a missing, unreadable or tui-less file leaves Claude's default.
func TestDeskCarriesTheUsersTUI(t *testing.T) {
	dir := t.TempDir()
	write := func(name, data string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	for path, want := range map[string]string{
		write("full.json", `{"model":"opus","tui":"fullscreen"}`): "fullscreen",
		write("none.json", `{"model":"opus"}`):                    "",
		write("bad.json", `{"tui":`):                              "",
		write("odd.json", `{"tui":3}`):                            "",
		filepath.Join(dir, "missing.json"):                        "",
		"":                                                        "",
	} {
		if got := userTUI(path); got != want {
			t.Errorf("userTUI(%s) = %q, want %q", filepath.Base(path), got, want)
		}
	}
	r, err := DeskRecipe(deskSpec(), "fullscreen")
	if err != nil {
		t.Fatal(err)
	}
	if set := r.Files[2].Data; !bytes.Contains(set, []byte(`"tui": "fullscreen"`)) {
		t.Errorf("the desk's settings lost the user's tui:\n%s", set)
	}
	r, err = DeskRecipe(deskSpec(), "")
	if err != nil {
		t.Fatal(err)
	}
	if set := r.Files[2].Data; bytes.Contains(set, []byte(`"tui"`)) {
		t.Errorf("the desk's settings name a tui the user didn't set:\n%s", set)
	}
}

// checkDeskGolden compares data with testdata/desk/name, or writes it
// there with -update.
func checkDeskGolden(t *testing.T, name string, data []byte) {
	t.Helper()
	path := filepath.Join("testdata", "desk", name)
	if *update {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run with -update to create it)", err)
	}
	if !bytes.Equal(data, want) {
		t.Errorf("%s differs from %s:\n%s", name, path, data)
	}
}

// attn mcp needs attn's absolute path; a bare name would run whatever the
// desk's PATH finds first.
func TestDeskRefusesARelativeAttn(t *testing.T) {
	spec := deskSpec()
	spec.MCP.Argv = []string{"attn", "mcp", "--as", "chief"}
	if _, err := DeskRecipe(spec, ""); err == nil {
		t.Error("a desk whose attn mcp is a bare name was given a recipe")
	}
}

// The desk's environment is the client's, as for any Claude attn starts,
// minus ATTN_INTERNAL, with auto memory off; from inside a session it is
// scrubbed of that session first, keeping auto memory off.
func TestDeskEnv(t *testing.T) {
	for _, tt := range []struct {
		name string
		env  []string
		want []string
	}{
		{"yours", []string{"HOME=/Users/test", "CLAUDE_CODE_USE_BEDROCK=1"},
			[]string{"HOME=/Users/test", "CLAUDE_CODE_USE_BEDROCK=1", "CLAUDE_CODE_DISABLE_AUTO_MEMORY=1"}},
		{"marked as attn's own work", []string{"HOME=/Users/test", "ATTN_INTERNAL=1"},
			[]string{"HOME=/Users/test", "CLAUDE_CODE_DISABLE_AUTO_MEMORY=1"}},
		{"auto memory on", []string{"CLAUDE_CODE_DISABLE_AUTO_MEMORY=0"},
			[]string{"CLAUDE_CODE_DISABLE_AUTO_MEMORY=1"}},
		{"from inside a session", []string{"HOME=/Users/test", "CLAUDECODE=1", "CLAUDE_CODE_SSE_PORT=1234"},
			[]string{"HOME=/Users/test", "CLAUDE_CODE_DISABLE_AUTO_MEMORY=1"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			env := DeskEnv(tt.env)
			if !slices.Equal(env, tt.want) {
				t.Errorf("env %q, want %q", env, tt.want)
			}
			// Launch then gives Claude exactly that.
			cmd, err := adapterWith(t, nil).Launch(node.RunSpec{Env: env})
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(cmd.Env, tt.want) {
				t.Errorf("launched with %q, want %q", cmd.Env, tt.want)
			}
		})
	}
}

// A Claude older than the checked version, or of unknown version, is
// refused with a reason; 2.1.304 and later host the desk.
func TestDeskVersion(t *testing.T) {
	for _, tt := range []struct {
		version string
		ok      bool
	}{
		{"2.1.304", true},
		{"2.1.310", true},
		{"2.2.0", true},
		{"2.1.303", false},
		{"2.1.304-beta.1", false},
		{"", false},
	} {
		t.Run(tt.version, func(t *testing.T) {
			dir := t.TempDir()
			bin := filepath.Join(dir, "claude")
			if tt.version != "" {
				file := filepath.Join(dir, "versions", tt.version)
				if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(file, nil, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(file, bin); err != nil {
					t.Fatal(err)
				}
			} else if err := os.WriteFile(bin, nil, 0o700); err != nil {
				t.Fatal(err)
			}
			_, err := adapterWith(t, func(c *Config) { c.ClaudeBin = bin }).Desk(deskSpec())
			switch {
			case tt.ok && err != nil:
				t.Errorf("refused: %v", err)
			case tt.ok:
			default:
				nd, refused := errors.AsType[*harness.NoDesk](err)
				if !refused || !strings.Contains(nd.Reason, "2.1.304 or later") {
					t.Errorf("err %v, want a refusal naming 2.1.304", err)
				}
			}
		})
	}
}

// No claude to start is the node's can't-start, as for Launch.
func TestDeskWithoutClaude(t *testing.T) {
	a := adapterWith(t, func(c *Config) {
		c.ClaudeBin = ""
		c.LookPath = func(string) (string, error) { return "", os.ErrNotExist }
	})
	if _, err := a.Desk(deskSpec()); !errors.Is(err, node.ErrCantStart) {
		t.Errorf("err %v, want ErrCantStart", err)
	}
}

// The memory part of the desk's prompt stays out of Claude's transcripts
// only while Claude doesn't record the prompt: the recipe holds the flag
// whatever the prompt, and a forget reaches the prompt file alone.
func TestDeskMemoryNeedsNoSnapshot(t *testing.T) {
	spec := deskSpec()
	spec.Prompt += "\n# Your memory\n\nyou #0 · 2026-11-17 · chief · prefers squash merges\n"
	r, err := DeskRecipe(spec, "")
	if err != nil {
		t.Fatal(err)
	}
	i := slices.Index(r.Args, "--system-prompt-snapshot")
	if i < 0 || i+1 >= len(r.Args) || r.Args[i+1] != "off" {
		t.Errorf("arguments %q: want --system-prompt-snapshot off", r.Args)
	}
	if string(r.Files[0].Data) != spec.Prompt || slices.ContainsFunc(r.Args, func(a string) bool { return strings.Contains(a, "squash") }) {
		t.Errorf("the memory is somewhere other than the prompt file")
	}
	var set struct {
		Permissions struct {
			Allow []string `json:"allow"`
			Ask   []string `json:"ask"`
		} `json:"permissions"`
	}
	if err := json.Unmarshal(r.Files[2].Data, &set); err != nil || !slices.Equal(set.Permissions.Ask, []string{"mcp__attn__memory_forget"}) {
		t.Errorf("permissions %+v, %v: want a forget always asked", set.Permissions, err)
	}
	if !slices.Equal(set.Permissions.Allow, []string{"WebSearch"}) {
		t.Errorf("allowed %q: want searches of the web alone", set.Permissions.Allow)
	}
}

// An agent of the chief's gets attn mcp beside its own servers, under a name of its
// own, and its card without being asked; as its first message does, it comes
// before --.
func TestSessionTools(t *testing.T) {
	mcp := harness.Command{Argv: []string{"/opt/attn/bin/attn", "mcp", "--as", "task:t-1"}, Env: []string{"ATTN_HOME=/h"}}
	b, args, err := (&Adapter{}).SessionTools("attn-task", mcp, "/h/chief-tasks/t-1.json", []string{"card"})
	if err != nil {
		t.Fatal(err)
	}
	const want = `{
  "mcpServers": {
    "attn-task": {
      "command": "/opt/attn/bin/attn",
      "args": [
        "mcp",
        "--as",
        "task:t-1"
      ],
      "env": {
        "ATTN_HOME": "/h"
      }
    }
  }
}
`
	if string(b) != want {
		t.Errorf("wrote %s\nwant %s", b, want)
	}
	if want := []string{"--mcp-config", "/h/chief-tasks/t-1.json", "--allowedTools", "mcp__attn-task__card"}; !slices.Equal(args, want) {
		t.Errorf("arguments %q, want %q", args, want)
	}
	if _, _, err := (&Adapter{}).SessionTools("attn-task", harness.Command{Argv: []string{"attn"}}, "/f", nil); err == nil {
		t.Error("took attn by a name on PATH")
	}
}
