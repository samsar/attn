//go:build e2e

package e2e

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/samsar/attn/internal/adapter/claude"
)

// The fake claude on a host, as the agents image links it: the native
// installer's layout, ~/.local/bin/claude naming the version's file, which
// the test mounts. Nothing of the test's environment reaches it there, so
// it keeps its state under ~/.e2e: the sessions attn started (hosted) and
// whether it is signed in (auth.json). It answers claude auth status and
// login, and its sessions run the hooks Claude's settings hold, as Claude
// does.
const (
	hostState = ".e2e"
	// accountEmail is the account the fake says it is signed in to, which
	// must never leave the host.
	accountEmail = "e2e-account@example.invalid"
	// loginCode is the code auth login takes as a browser's.
	loginCode = "e2e-code"
)

// onAHost is set when the binary runs as a host's claude.
var onAHost bool

// claudeOnAHost is the fake claude run as a host's: its state under its
// home, set where its environment names none.
func claudeOnAHost() int {
	onAHost = true
	home, err := os.UserHomeDir()
	if err != nil {
		fmt.Fprintln(os.Stderr, "fake claude:", err)
		return 1
	}
	state := filepath.Join(home, hostState)
	for name, value := range map[string]string{
		modeEnv: "claude", hostedEnv: filepath.Join(state, "hosted"), agentsEnv: filepath.Join(state, "agents.json"),
	} {
		if os.Getenv(name) == "" {
			if err := os.Setenv(name, value); err != nil {
				fmt.Fprintln(os.Stderr, "fake claude:", err)
				return 1
			}
		}
	}
	switch args := os.Args[1:]; {
	case slices.Equal(args, []string{"auth", "status", "--json"}):
		return fakeAuthStatus(filepath.Join(state, "auth.json"))
	case slices.Equal(args, []string{"auth", "login"}):
		return fakeAuthLogin(filepath.Join(state, "auth.json"))
	}
	return fakeClaude()
}

// authFile is what the fake keeps of its sign-in.
type authFile struct {
	LoggedIn   bool   `json:"loggedIn"`
	AuthMethod string `json:"authMethod"`
}

// fakeAuthStatus prints the sign-in as Claude 2.1.327 does, with the
// account's email, and exits 1 signed out.
func fakeAuthStatus(path string) int {
	st := authFile{AuthMethod: "none"}
	if b, err := os.ReadFile(path); err == nil && json.Unmarshal(b, &st) != nil {
		fmt.Fprintln(os.Stderr, "fake claude: auth.json isn't JSON")
		return 2
	}
	out := map[string]any{"loggedIn": st.LoggedIn, "authMethod": st.AuthMethod, "apiProvider": "firstParty"}
	if st.LoggedIn {
		out["email"], out["orgName"] = accountEmail, "E2E Org"
	}
	if err := json.NewEncoder(os.Stdout).Encode(out); err != nil {
		return 2
	}
	if !st.LoggedIn {
		return 1
	}
	return 0
}

// fakeAuthLogin prints a link to open, reads the code from its terminal
// and signs in when it is loginCode.
func fakeAuthLogin(path string) int {
	fmt.Print("Browser didn't open? Use the url below to sign in:\r\n\r\nhttps://claude.invalid/oauth/authorize?e2e\r\n\r\nPaste code here if prompted > ")
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil || strings.TrimSpace(line) != loginCode {
		fmt.Print("\r\nOAuth error: invalid code\r\n")
		return 1
	}
	b, err := json.Marshal(authFile{LoggedIn: true, AuthMethod: "claude.ai"})
	if err != nil || os.MkdirAll(filepath.Dir(path), 0o700) != nil || os.WriteFile(path, b, 0o600) != nil {
		return 1
	}
	fmt.Print("\r\nLogin successful.\r\n")
	return 0
}

// settingsHooks is each command Claude's settings run for event, as a
// host's Claude reads them: CLAUDE_CONFIG_DIR's settings, else ~/.claude's.
func settingsHooks(event string) []string {
	dir := os.Getenv("CLAUDE_CONFIG_DIR")
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil
		}
		dir = filepath.Join(home, ".claude")
	}
	b, err := os.ReadFile(filepath.Join(dir, "settings.json"))
	if err != nil {
		return nil
	}
	var settings struct {
		Hooks map[string][]struct {
			Hooks []struct {
				Command string `json:"command"`
			} `json:"hooks"`
		} `json:"hooks"`
	}
	if json.Unmarshal(b, &settings) != nil {
		return nil
	}
	var commands []string
	for _, group := range settings.Hooks[event] {
		for _, h := range group.Hooks {
			commands = append(commands, h.Command)
		}
	}
	return commands
}

// hookCommands is what a fake session runs for event: on a host, the
// commands Claude's settings hold; on this Mac, attn's hook on PATH.
func hookCommands(event string) []string {
	if onAHost {
		return settingsHooks(event)
	}
	return []string{claude.HookCommand(event)}
}

// runEach runs each of commands through sh, input on its stdin, as Claude
// runs a command hook.
func runEach(commands []string, input []byte) {
	for _, command := range commands {
		hook := exec.Command("/bin/sh", "-c", command)
		hook.Stdin = strings.NewReader(string(input))
		_ = hook.Run() // attn's hook always exits 0, printing nothing
	}
}

// noteTranscript appends prompt to session's transcript, where a host's
// Claude keeps it (its config folder's projects, keyed by cwd), so a resume
// there finds the conversation.
func noteTranscript(session, cwd, prompt string) {
	dir := os.Getenv("CLAUDE_CONFIG_DIR")
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return
		}
		dir = filepath.Join(home, ".claude")
	}
	dir = filepath.Join(dir, "projects", strings.NewReplacer("/", "-", ".", "-").Replace(cwd))
	line, err := json.Marshal(map[string]any{"type": "user", "sessionId": session, "message": map[string]string{"role": "user", "content": prompt}})
	if err != nil || os.MkdirAll(dir, 0o700) != nil {
		return
	}
	_ = appendLine(filepath.Join(dir, session+".jsonl"), json.RawMessage(line)) // a resume without it says why
}
