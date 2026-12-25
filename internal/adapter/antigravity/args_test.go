package antigravity

import (
	"slices"
	"strings"
	"testing"
)

// What attn keeps of an agy's arguments, what a start and a resume give of them,
// and what it starts none with, however each option is spelled.
func TestArguments(t *testing.T) {
	for _, tt := range []struct {
		args    string // split at spaces
		start   string // after --no-server
		carried string
		again   string // on a resume, after the conversation and --no-server
		refuses string // the words it is named by, "" for none
	}{
		{args: ""},
		{
			args: "--effort high --mode=plan --add-dir ../lib --add-dir=../more --agent a --settings s.json --project p --sandbox", start: "=",
			carried: "=", again: "=",
		},
		{args: "--dangerously-skip-permissions", start: "=", carried: "=", again: "="},
		{args: "--model m --effort low", start: "=", carried: "=", again: "--effort low"},
		{args: "--model=m", start: "=", carried: "="},
		{args: "-i look --sandbox", start: "=", carried: "--sandbox -i", again: "--sandbox"},
		{args: "--prompt-interactive=look", start: "=", carried: "-i"},
		{args: "-i --server", start: "--server", carried: "-i", refuses: "-i is given"}, // what may be an option is no prompt
		{args: "--new-project --sandbox", start: "=", carried: "--sandbox", again: "--sandbox"},
		{args: "--no-server --sandbox --no-server", start: "--sandbox", carried: "--sandbox", again: "--sandbox"},
		{args: "--no-server=false", start: "", carried: ""},

		{args: "--model", start: "=", refuses: "--model=…"},
		{args: "--add-dir --sandbox", start: "=", carried: "--sandbox", again: "--sandbox", refuses: "--add-dir=…"},
		{args: "-p hi", start: "=", refuses: "leave out -p"},
		{args: "--print=hi", start: "=", refuses: "leave out --print"},
		{args: "--output-format json", start: "=", refuses: "leave out --output-format"},
		{args: "--server", start: "=", refuses: "leave out --server"},
		{args: "--hub h", start: "=", refuses: "leave out --hub"},
		{args: "--remote-agent a", start: "=", refuses: "leave out --remote-agent"},
		{args: "--remote-control", start: "=", refuses: "leave out --remote-control"},
		{args: "--conversation " + convA, start: "=", refuses: "leave out --conversation"},
		{args: "-r " + convA, start: "=", refuses: "leave out -r"},
		{args: "-c --sandbox", start: "=", carried: "--sandbox", again: "--sandbox", refuses: "leave out -c"},
		{args: "--log-file l", start: "=", refuses: "leave out --log-file"},
		{args: "--gemini_dir=/g", start: "=", refuses: "leave out --gemini_dir"},
		{args: "--version", start: "=", refuses: "leave out --version"},
		{args: "--dream=x --sandbox", start: "=", carried: "--sandbox", again: "--sandbox", refuses: "leave out --dream"},
		{args: "plugin list", start: "=", refuses: "not agy plugin"},
		{args: "words", start: "=", refuses: "put -i before it"},
		{args: "--sandbox -- --model", start: "=", carried: "--sandbox", again: "--sandbox", refuses: "put -i before it"},
	} {
		same := func(want string) []string {
			if want == "=" {
				want = tt.args
			}
			return strings.Fields(want)
		}
		args := strings.Fields(tt.args)
		if got, want := Start(args), append([]string{"--no-server"}, same(tt.start)...); !slices.Equal(got, want) {
			t.Errorf("Start(%q) = %q, want %q", tt.args, got, want)
		}
		kept := Carried(args)
		if !slices.Equal(kept, same(tt.carried)) {
			t.Errorf("Carried(%q) = %q, want %q", tt.args, kept, tt.carried)
		}
		if again := Carried(kept); !slices.Equal(again, kept) {
			t.Errorf("Carried(%q), taken again = %q, want %q", tt.args, again, kept)
		}
		want := append([]string{"--conversation", convA, "--no-server"}, same(tt.again)...)
		if got := Resume(convA, kept, ""); !slices.Equal(got, want) {
			t.Errorf("Resume with %q = %q, want %q", tt.args, got, want)
		}
		if why := Refuses(args); (why != "") != (tt.refuses != "") || !strings.Contains(why, tt.refuses) {
			t.Errorf("Refuses(%q) = %q, want it to say %q", tt.args, why, tt.refuses)
		}
	}
}

// Of its own, attn gives agy no option but the conversation and to run it in its
// own process: none, above all, that has agy ask you less than your settings do.
func TestAttnChoosesNothingForYou(t *testing.T) {
	if got := Start(nil); !slices.Equal(got, []string{"--no-server"}) {
		t.Errorf("a start: %q", got)
	}
	if got := Resume(convA, nil, ""); !slices.Equal(got, []string{"--conversation", convA, "--no-server"}) {
		t.Errorf("a resume: %q", got)
	}
}

// A prompt can hold anything: what is kept of it, and what is said of arguments
// refused, never has its words.
func TestAPromptIsNeitherKeptNorSaid(t *testing.T) {
	const words = "planted words"
	for _, args := range [][]string{{"-i", words}, {"-i=" + words}, {"--prompt-interactive", words}, {"-i", words, "-i", words}} {
		if got := Carried(args); !slices.Equal(got, []string{"-i"}) || !Prompted(args) || !Prompted(got) {
			t.Errorf("Carried(%q) = %q, prompted %t", args, got, Prompted(args))
		}
		if got := Start(Carried(args)); !slices.Equal(got, []string{"--no-server"}) {
			t.Errorf("started afresh with what was kept of %q: %q", args, got)
		}
	}
	for _, args := range [][]string{{words}, {"--", words}, {"--sandbox", words}, {"-p", words}, {"--dream=" + words}, {"--model=x", "-i", words, words}} {
		if why := Refuses(args); why == "" || strings.Contains(why, "planted") {
			t.Errorf("Refuses(%q) = %q", args, why)
		}
	}
	if !Prompted([]string{"--sandbox", "--model", "-i"}) || Prompted([]string{"--sandbox", "-p", "x"}) {
		t.Error("a first prompt is told by its option alone")
	}
}

// The options are named once, and the table says of each what readArgs goes by.
func TestOptionsAreNamedOnce(t *testing.T) {
	seen := map[string]bool{}
	for _, o := range options {
		for _, name := range o.names {
			if seen[name] || o.use == 0 || (o.use == refuse) != (o.why != "") {
				t.Errorf("%s: %+v", name, o)
			}
			if takes := slices.Contains(valued, name); takes != o.valued {
				t.Errorf("%s takes a value is %t here, %t as a command line is read", name, o.valued, takes)
			}
			seen[name] = true
		}
	}
	for _, name := range valued {
		if !seen[name] {
			t.Errorf("%s isn't in the table", name)
		}
	}
}

// A command line of attn's own is read back as what it is.
func TestItsOwnCommandLineIsRead(t *testing.T) {
	args := []string{"--model", "m", "--sandbox", "-i", "look"}
	if got := readArgs(append([]string{"/opt/agy"}, Start(args)...)); got != (start{noServer: true}) {
		t.Errorf("a start: %+v", got)
	}
	if got := readArgs(append([]string{"/opt/agy"}, Resume(convA, args, "m")...)); got != (start{conversation: convA, names: 1, noServer: true}) {
		t.Errorf("a resume: %+v", got)
	}
}
