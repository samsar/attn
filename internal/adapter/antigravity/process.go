package antigravity

import (
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// command is agy's executable, by which its processes are found.
const command = "agy"

// agyFile matches the name of a file that is agy: the one on PATH, or the one
// an update renamed as it put the new one in its place, which agys started
// before it still run from.
var agyFile = regexp.MustCompile(`^agy(\.[0-9]+\.old)?$`)

// cutName is how short the kernel cuts a process's name (16 bytes on macOS, 15
// on Linux), and cutAgy matches a renamed agy's cut so.
const cutName = 15

var cutAgy = regexp.MustCompile(`^agy\.[0-9]+$`)

// isAgy reports whether name, a file's or a process's as the kernel keeps it,
// is agy's.
func isAgy(name string) bool {
	return agyFile.MatchString(name) || len(name) >= cutName && cutAgy.MatchString(name)
}

// use is what an agy process is for, by its command line.
type use int

const (
	useSession use = iota // a session of its own in a terminal
	usePrint              // one prompt and out (-p)
	useServer             // the shared server
	useOther              // a subcommand that shows no session of its own, or its help or version
)

// start is what an agy's command line says of how it began: what for, the
// conversation it was told to open, how many times it was told one, whether to
// go on with the last one (goesOn), and whether on the shared server or never there
// (noServer), as each agy that attn starts. home is the one it names, "" where it names
// none plainly.
type start struct {
	use          use
	conversation string
	names        int
	home         string
	goesOn       bool
	onServer     bool
	noServer     bool
}

// valued are agy's options that take a value, as its next argument or after
// "=" (agy 1.6.4's --help).
var valued = []string{
	"--add-dir", "--agent", "--conversation", "--effort", "--gemini_dir", "--hub", "--hub-port", "--input-format",
	"--json-schema", "--log-file", "--mode", "--model", "--output-format", "--print-timeout", "--project",
	"--prompt-interactive", "-i", "--remote-agent", "--resume", "-r", "--settings", "--print", "--prompt", "-p",
}

// subcommands are agy's (1.6.4). None is a session of its own in a terminal:
// agentview shows those of the shared server.
var subcommands = []string{
	"acp", "agent", "agents", "agentview", "changelog", "conversations", "help", "install", "login", "logout", "mcp",
	"mic-serve", "models", "plugin", "plugins", "remote-control", "server", "update", "usage", "version",
}

// conversationID is the shape of agy's conversation ids, each the name of its
// files.
var conversationID = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z-]{0,127}$`)

// readArgs reads argv, an agy's command line, as agy does.
func readArgs(argv []string) start {
	var s start
	homes := 0
	lacks := false // the option before has no value, which this one may be
	for i := 1; i < len(argv); i++ {
		a := argv[i]
		if a == "--" {
			break
		}
		if !strings.HasPrefix(a, "-") {
			// The first word that is no option's is a subcommand.
			if s.use == useSession && slices.Contains(subcommands, a) {
				s.use = useOther
				if a == "server" {
					s.use = useServer
				}
			}
			break
		}
		name, value, inline := strings.Cut(a, "=")
		lacked := lacks
		if lacks = false; !inline && slices.Contains(valued, name) {
			if i+1 < len(argv) && !strings.HasPrefix(argv[i+1], "-") {
				i++
				value = argv[i]
			} else {
				lacks = true
			}
		}
		switch name {
		case "-p", "--print", "--prompt":
			s.use = usePrint
		case "--conversation", "--resume", "-r":
			s.names++
			if conversationID.MatchString(value) {
				s.conversation = value
			}
		case "--continue", "-c":
			s.goesOn = true
		case "--server":
			s.onServer = true
		case noServer:
			s.noServer = !inline // with a value it may say the opposite
		case "--gemini_dir":
			homes++
			if !lacked {
				s.home = value
			}
		case "--help", "-h", "--version":
			s.use = useOther // not -v, which agy's help doesn't have: it may be another option's
		}
	}
	if homes != 1 || !filepath.IsAbs(s.home) {
		s.home = ""
	}
	return s
}

// saysVersion reports whether argv is an agy that only says its version, as attn has
// it do. It is on no conversation, so no other agy is in doubt once it has gone.
func saysVersion(argv []string) bool { return len(argv) == 2 && argv[1] == "--version" }

// Shares reports whether argv is agy's shared server: any agy started as one. A
// command of a hosted agent's can have begun it, for sessions of yours that go on
// in it.
func Shares(argv []string) bool {
	return len(argv) > 0 && isAgy(filepath.Base(argv[0])) && readArgs(argv).use == useServer
}

// Matches reports whether argv is an agy with a session of its own in a
// terminal: not a subcommand, a print session or the shared server. An agy
// started under another name can't be told from its command line; Observe goes
// by the file it runs too.
func Matches(argv []string) bool {
	return len(argv) > 0 && isAgy(filepath.Base(argv[0])) && readArgs(argv).use == useSession
}
