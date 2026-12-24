package hookfile

import (
	"path/filepath"
	"regexp"
	"strings"
)

// quietly ends the command of attn's hook. If attn is missing the hook still
// succeeds, and says nothing: a harness would show a failure in every session
// at every turn, while the board already reports quiet hooks and attn doctor
// says why.
const quietly = " 2>/dev/null || true"

// Command is the command of a hook that has the attn at path, or on PATH where
// path is attn alone, take event, what follows attn hook. A path a shell would
// read specially is single-quoted.
func Command(path, event string) string { return shellQuote(path) + " hook " + event + quietly }

// EventOf is what follows attn hook in command, one that Command wrote for
// any attn or that you wrote, with or without what ends it; false for any
// other command. Its executable is attn on PATH, or an absolute path whose
// file is named attn (or the same in shell quotes).
func EventOf(command string) (string, bool) {
	exe, event, ok := strings.CutLast(strings.TrimSuffix(strings.TrimSpace(command), quietly), " hook ")
	if !ok {
		return "", false
	}
	switch exe = strings.TrimSpace(exe); {
	case exe == "attn":
		return event, true
	case strings.HasPrefix(exe, "'") && strings.HasSuffix(exe, "'") && len(exe) >= 2:
		exe = strings.ReplaceAll(exe[1:len(exe)-1], `'\''`, "'")
	}
	return event, filepath.IsAbs(exe) && filepath.Base(exe) == "attn"
}

// shellSafe is what the shell reads as one plain word, unchanged.
var shellSafe = regexp.MustCompile(`^[A-Za-z0-9._+@/:-]+$`)

// shellQuote returns s as one word for /bin/sh: unchanged when it holds
// only characters a shell reads as themselves, else single-quoted.
func shellQuote(s string) string {
	if shellSafe.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
