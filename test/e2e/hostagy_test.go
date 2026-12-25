//go:build e2e

package e2e

import (
	"bufio"
	"cmp"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

// The fake agy on a host: this binary, copied there as agy's installer puts one. Nothing
// of the test's environment reaches it, so agyState, which the test makes in the home
// there, says that the home is a test's: the fake runs in no other that is its user's own
// (realhome). It holds agy's schemas, and what the fake notes. Its sign-in is in agy's
// file alone, as where there is no keyring, and it looks there only when it is told to, as
// an agy that doesn't run under ssh does. A new sign-in ends the one it has as it begins:
// whether agy's does isn't known, and this is the worse of the two.
const (
	agyState = hostState + "/agy"
	// hostAgyAt is where it is on a host, which its login PATH's agy links to.
	hostAgyAt = agyState + "/bin/agy"
	// agyLogins, in agyState, has an agyLogin a line for each agy login.
	agyLogins = "logins"
	agyLink   = "https://agy.invalid/login?e2e"
	agyCode   = "e2e-agy-code"
	// agyTokenFile is the sign-in in agy's home, which names the account, and agyFileEnv
	// the variable that has agy look there.
	agyTokenFile = "antigravity-cli/antigravity-oauth-token-unified"
	agyFileEnv   = "AGY_CLI_FORCE_FILE_TOKEN_STORAGE"
)

// agyLogin is how an agy login was run.
type agyLogin struct {
	Args   []string `json:"args"`
	InFile bool     `json:"in_file"`
}

// agyOnAHost is agyState's folder where this runs as a host's agy, and "" elsewhere.
func agyOnAHost() string {
	dir := filepath.Join(os.Getenv("HOME"), agyState)
	if _, err := os.Stat(dir); err != nil || runtime.GOOS != "linux" {
		return ""
	}
	return dir
}

// agyNotes is the file called name of those that the fake writes for a test, or that a
// test has it go by: in the user's home, or on a host in agyState there.
func agyNotes(name string) string {
	return filepath.Join(cmp.Or(agyOnAHost(), os.Getenv("HOME")), name)
}

// hostAgyLogin is agy login on a host whose agyState is dir and whose agy's home is home:
// --status, or a sign-in by a code you paste.
func hostAgyLogin(dir, home string, argv []string) int {
	fail := func(err error) int {
		fmt.Fprintln(os.Stderr, "Error:", err)
		return 1
	}
	login := agyLogin{Args: argv, InFile: os.Getenv(agyFileEnv) == "1"}
	if err := appendLine(filepath.Join(dir, agyLogins), login); err != nil {
		return fail(err)
	}
	token := filepath.Join(home, agyTokenFile)
	if slices.Contains(argv, "--status") {
		if _, err := os.Stat(token); err != nil || !login.InFile {
			fmt.Fprint(os.Stderr, agySignedOut)
			return 1
		}
		fmt.Print(agySignedIn)
		return 0
	}
	if !login.InFile || !slices.Contains(argv, "--no-browser") {
		return fail(errors.New("this would open a browser, or sign in where no agy of attn's looks"))
	}
	if err := os.Remove(token); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fail(err)
	}
	fmt.Printf("Open this link in your browser:\r\n%s\r\n\r\nPaste the code here: ", agyLink)
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil || strings.TrimSpace(line) != agyCode {
		return fail(errors.New("invalid code"))
	}
	if err := errors.Join(os.MkdirAll(filepath.Dir(token), 0o700), os.WriteFile(token, []byte(agyAccount), 0o600)); err != nil {
		return fail(err)
	}
	fmt.Print("\r\nSigned in.\r\n")
	return 0
}
