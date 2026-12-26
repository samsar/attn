//go:build e2e

package e2e

import (
	"bufio"
	"bytes"
	"cmp"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	_ "modernc.org/sqlite"

	"github.com/samsar/attn/internal/adapter/realhome"
	"github.com/samsar/attn/internal/model"
)

// fakeAgy is Google's agy (1.6.4), as copies of this binary called agy run it. It
// keeps in ~/.gemini what the real one does and attn reads: a log each agy holds
// open, the lock of the conversation it shows, a database and a transcript for each
// conversation and a list of them; and it runs the hooks of the plugins there, by
// sh -c. It takes agy's own options: --conversation, --no-server, -i and -p among
// them.
//
// A test drives one by lines on hooksEnv's FIFO (startFIFOHelper), each a verb of
// agyRun.do. One that attn runs in its tmux has none: it notes how it was started
// (agyStart), and makes a FIFO of its own.
//
// To have it do more: what a line has it do is a case of do, a step written goes
// through set and, once it ends, through writes, and what it answers without a
// session is in answers.
func fakeAgy(argv []string) int {
	args := readAgyArgs(argv)
	home, onHost := filepath.Join(os.Getenv("HOME"), ".gemini"), agyOnAHost()
	if err := realhome.CheckPath(model.HarnessAntigravity, home); err != nil && onHost == "" { // the real one's things are there
		fmt.Fprintln(os.Stderr, "fake agy:", err)
		return 97
	}
	if onHost != "" && args.command == "login" {
		return hostAgyLogin(onHost, home, argv)
	}
	if out, code, ok := answers(home, argv, args); ok {
		fmt.Print(out)
		return code
	}
	a := &agyRun{args: args, home: home, dbs: map[string]*sql.DB{}, newest: map[string]agyStep{}}
	if err := a.serve(); err != nil {
		fmt.Fprintln(os.Stderr, "fake agy:", err)
		return 1
	}
	return 0
}

const agyVersion = "1.6.4"

// agyUpdated, beside the program, is the version it is instead, as after an update.
const agyUpdated = "agy-updated"

// agyIs is the version of the agy that runs.
func agyIs() string {
	if self, err := os.Executable(); err == nil {
		if b, err := os.ReadFile(filepath.Join(filepath.Dir(self), agyUpdated)); err == nil {
			return string(b)
		}
	}
	return agyVersion
}

// agySlow, beside the program, has the agy that is asked its version next take as long
// as it says, once: macOS checks a program that is new as it first starts, one after
// another. That agy writes its pid to agySlowPID, beside it too.
const (
	agySlow    = "agy-slow"
	agySlowPID = "agy-slow.pid"
)

// agyAccount is what login --status names, which attn must never repeat. It answers in the
// words of agy 1.6.4, by which attn tells the two apart.
const (
	agyAccount   = "planted-account@fake.example"
	agySignedIn  = "Signed in as " + agyAccount + " (Google OAuth).\n"
	agySignedOut = "Error: not signed in; run 'agy login' to sign in\n"
)

// answers is what agy prints and exits with for a command that shows no session;
// ok is false for any other. A test sets what it says by a file in its home:
// signed-out, by being there, and usage.json, by what it holds; and by agyFails
// and agyHolds.
func answers(home string, argv []string, args agyArgs) (out string, code int, ok bool) {
	switch {
	case slices.Contains(argv, "--version"):
		if self, err := os.Executable(); err == nil {
			slow := filepath.Join(filepath.Dir(self), agySlow)
			if b, err := os.ReadFile(slow); err == nil && os.Remove(slow) == nil {
				takes, err := time.ParseDuration(string(b))
				if err = errors.Join(err, os.WriteFile(filepath.Join(filepath.Dir(self), agySlowPID), []byte(strconv.Itoa(os.Getpid())), 0o600)); err != nil {
					return err.Error() + "\n", 97, true
				}
				time.Sleep(takes)
			}
		}
		return agyIs() + "\n", 0, true
	case args.command == "login" && slices.Contains(argv, "--status"):
		if _, err := os.Stat(filepath.Join(home, "signed-out")); err == nil {
			return agySignedOut, 1, true
		}
		return agySignedIn, 0, true
	case args.command == "usage" && slices.Contains(argv, "--json"):
		if err := agyIsAsked(home, argv, args); err != nil {
			fmt.Fprintln(os.Stderr, "fake agy:", err)
			return "", 97, true
		}
		for end := time.Now().Add(14 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) { // attn gives it 15
			if _, err := os.Stat(agyNotes(agyHolds)); err != nil {
				break
			}
		}
		if _, err := os.Stat(agyNotes(agyFails)); err == nil {
			fmt.Fprintln(os.Stderr, "planted words of", agyAccount)
			return "", 3, true
		}
		if b, err := os.ReadFile(filepath.Join(home, "usage.json")); err == nil {
			return string(b), 0, true
		}
		return agyUsage, 0, true
	}
	return "", 0, false
}

// In the user's home, beside agy's: agyAsked has an agyQuestion a line for each time
// an agy was asked for the usage. By being there, agyFails has it fail, and agyHolds
// has it wait with its answer.
const (
	agyAsked = "agy-asked"
	agyFails = "agy-fails"
	agyHolds = "agy-holds"
)

// agyQuestion is how an agy was asked for the usage. Env is what it was given of
// agy's own variables, and whether as attn's own work.
type agyQuestion struct {
	PID  int
	Args []string
	Dir  string
	Env  []string
}

// agyIsAsked notes the question, and leaves a file in the home agy was given, as the
// real one does wherever it starts: ~/.gemini, home, where it was given none.
func agyIsAsked(home string, argv []string, args agyArgs) error {
	q := agyQuestion{PID: os.Getpid(), Args: argv}
	for _, v := range os.Environ() {
		if strings.HasPrefix(v, "ANTIGRAVITY_") || strings.HasPrefix(v, "AGY_CLI_") || strings.HasPrefix(v, "ATTN_INTERNAL=") {
			q.Env = append(q.Env, v)
		}
	}
	slices.Sort(q.Env)
	var err error
	if q.Dir, err = os.Getwd(); err != nil {
		return err
	}
	line, err := json.Marshal(q)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(agyNotes(agyAsked), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(append(line, '\n'))
	if err := errors.Join(err, f.Close()); err != nil {
		return err
	}
	if dir, ok := args.one("--gemini_dir"); ok {
		home = dir
	}
	if err := realhome.CheckPath(model.HarnessAntigravity, home); err != nil {
		return err
	}
	cache := filepath.Join(home, "antigravity-cli", "cache")
	return errors.Join(os.MkdirAll(cache, 0o700), os.WriteFile(filepath.Join(cache, "onboarding.json"), []byte("{}"), 0o600))
}

const agyUsage = `{"conversation_id":"","status":"SUCCESS","num_turns":0,"command":{"name":"usage","data":{"groups":[
 {"name":"Gemini Models","buckets":[
  {"id":"gemini-weekly","window":"weekly","remaining_fraction":0.75,"reset_time":"2030-01-08T12:00:00Z"},
  {"id":"gemini-5h","window":"5h","remaining_fraction":0.5,"reset_time":"2030-01-01T05:00:00Z"}]},
 {"name":"Claude and GPT models","buckets":[
  {"id":"3p-weekly","window":"weekly","remaining_fraction":1},
  {"id":"3p-5h","window":"5h","remaining_fraction":1}]}]}}}
`

// agyArgs is what a fake agy reads of its command line: the subcommand, "" for a
// session, and its options, by name, each with its value or "".
type agyArgs struct {
	command string
	options map[string]string
}

func readAgyArgs(argv []string) agyArgs {
	valued := []string{"--conversation", "--resume", "-r", "-i", "--prompt-interactive", "-p", "--print", "--prompt", "--model", "--effort", "--mode", "--add-dir", "--agent", "--settings", "--log-file", "--gemini_dir"}
	args := agyArgs{options: map[string]string{}}
	for i := 0; i < len(argv); i++ {
		name, value, inline := strings.Cut(argv[i], "=")
		if !strings.HasPrefix(name, "-") {
			args.command = name
			break
		}
		if !inline && slices.Contains(valued, name) && i+1 < len(argv) {
			i++
			value = argv[i]
		}
		args.options[name] = value
	}
	return args
}

// one is the value of the first of names given, and whether one was.
func (a agyArgs) one(names ...string) (string, bool) {
	for _, name := range names {
		if v, ok := a.options[name]; ok {
			return v, true
		}
	}
	return "", false
}

// agyStart is what an agy that attn runs notes as it starts, a line each in agyStarts
// in the user's home: its program, its arguments, its folder, its process, and the names of its
// variables that tie it to a session of agy's, of which attn gives it none. On a host
// also whether it is told to look for its sign-in in the file, and whether it has the
// login shell's environment, or anything of the Mac's.
type agyStart struct {
	Program string   `json:"program"`
	Args    []string `json:"args"`
	Dir     string   `json:"dir"`
	PID     int      `json:"pid"`
	Session []string `json:"session"`
	InFile  bool     `json:"in_file"`
	Login   bool     `json:"login"`
	Mac     bool     `json:"mac"`
}

const (
	agyStarts = "agy-starts"
	// agyDriven begins the name of the FIFO an agy that attn runs is driven by, in the
	// user's home; its pid ends it, and .acks that of the file it says it did a line in.
	agyDriven = "agy-driven-"
	// agyTwice, in the user's home, has a line for each time an agy came to a
	// conversation that another had.
	agyTwice = "agy-twice"
	// agyAsks is the file of a folder that agy asks you about before it opens anything
	// there. "trust" is the answer, which it keeps: it asks no more there.
	agyAsks = "asks"
	// agyLingers, in the user's home, is how long the next agy to end takes to
	// (time.Duration), its conversation still its own. It removes the file as it begins to.
	agyLingers = "agy-lingers"
	// agyLetsGo, there too, has one that takes its time exit at once.
	agyLetsGo = "agy-lets-go"
)

// agyRun is a fake agy that runs.
type agyRun struct {
	args agyArgs
	home string // ~/.gemini
	mu   sync.Mutex
	log  *os.File
	list *sql.DB
	// shows is the conversation it is on, "" before its first prompt, and child
	// its subagent's there. lock is that of shows, nil where another agy has it.
	shows, child string
	lock         *os.File
	dbs          map[string]*sql.DB // the conversations it has open
	newest       map[string]agyStep // the step each is at, by conversation
	invocations  int
	shown        *agyScreen // of one that attn runs, once it has a prompt
}

// agyStep is a step as it began.
type agyStep struct {
	idx  int
	tool string
	at   time.Time
}

// The steps' types and statuses, as agy numbers them.
const (
	agyPrompt, agyReply, agySystem, agyTool                              = 14, 15, 101, 132
	agyRunning, agyDone, agyCanceled, agyFailed, agyWriting, agyAwaiting = 2, 3, 6, 7, 8, 9
)

func (a *agyRun) path(name ...string) string {
	return filepath.Join(append([]string{a.home, "antigravity-cli"}, name...)...)
}

// serve is what agy does from its start to its end.
func (a *agyRun) serve() error {
	if text, once := a.args.one("-p", "--print", "--prompt"); once {
		return a.print(text)
	}
	if a.args.command == "" {
		if err := a.begin(); err != nil {
			return err
		}
	}
	lines, acks, err := a.driven()
	if err != nil {
		return err
	}
	_, err = os.Stat(agyAsks)
	asks := a.args.command == "" && err == nil
	ended := make(chan os.Signal, 1)
	signal.Notify(ended, syscall.SIGTERM, syscall.SIGHUP)
	go func() {
		<-ended
		a.mu.Lock() // for good: it does nothing more
		path := agyNotes(agyLingers)
		if b, err := os.ReadFile(path); err == nil && os.Remove(path) == nil {
			takes, _ := time.ParseDuration(string(b))
			for until := time.Now().Add(takes); time.Now().Before(until); time.Sleep(50 * time.Millisecond) {
				if _, err := os.Stat(agyNotes(agyLetsGo)); err == nil {
					break
				}
			}
		}
		a.says("server.go:6959", "Language server shutting down")
		os.Exit(0) //nolint:revive // it is agy's own process, which ends on the signal
	}()
	if asks {
		fmt.Print("Do you trust the contents of this folder?\r\n")
	} else if a.args.command == "" {
		a.mu.Lock()
		err := errors.Join(a.opens(), a.screen())
		a.mu.Unlock()
		if err != nil {
			return err
		}
	}
	if lines == nil {
		select {}
	}
	for lines.Scan() {
		verb, rest, _ := strings.Cut(lines.Text(), " ")
		a.mu.Lock()
		var out string
		var err error
		switch {
		case verb == "trust" && asks:
			asks, err = false, errors.Join(os.Remove(agyAsks), a.opens(), a.screen())
		case asks:
			err = errors.New("it asks whether you trust the folder")
		default:
			out, err = a.do(verb, rest)
		}
		a.mu.Unlock()
		ack, openErr := os.OpenFile(acks, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
		if openErr != nil {
			return openErr
		}
		fmt.Fprintf(ack, "%s exit=%v output=%q\n", verb, err, out)
		ack.Close()
	}
	select {} // until the test ends it
}

// driven is where the lines come from that drive it, and the file it says in that it
// did one; no lines for one that nothing drives.
func (a *agyRun) driven() (lines *bufio.Scanner, acks string, err error) {
	if path := os.Getenv(hooksEnv); path != "" {
		fifo, err := os.Open(path)
		return bufio.NewScanner(fifo), os.Getenv(acksEnv), err
	}
	if os.Getenv("TMUX") == "" || a.args.command != "" {
		return nil, "", nil
	}
	start := agyStart{
		Program: os.Args[0], Args: os.Args[1:], PID: os.Getpid(),
		InFile: os.Getenv(agyFileEnv) == "1", Login: os.Getenv(loginMark) != "", Mac: os.Getenv(macOnly) != "",
	}
	if start.Dir, err = os.Getwd(); err != nil {
		return nil, "", err
	}
	for _, v := range os.Environ() {
		if name, _, _ := strings.Cut(v, "="); strings.HasPrefix(name, "ANTIGRAVITY_") {
			start.Session = append(start.Session, name)
		}
	}
	path := agyNotes(agyDriven + strconv.Itoa(start.PID))
	if lines, err = commandsAt(path); err != nil {
		return nil, "", err
	}
	return lines, path + ".acks", appendLine(agyNotes(agyStarts), start)
}

// do does what a line says, and returns what a hook printed other than {}:
//
//	prompt <text>    begins a turn, in a new conversation if it is on none
//	waits <tool> [command]  has the turn wait on you, to approve tool or, for ask_question, to answer
//	answer <yes|no>  ends that wait: the turn goes on, or is over
//	stop [left]      ends the turn; with left, a command it began runs on, its step before the reply
//	wakes            ends that command, and has the agent go on by itself, as agy does
//	rewind           takes back your last prompt and what came of it, between turns
//	agent <line>     does line in a subagent, begun by the first prompt
//	clear            goes to a new conversation, which has no prompt yet
//	open <conversation>  goes to that one
//	quit             ends it in order
//	hook <event> <conversation>  runs event's hooks for a conversation, and does nothing else
//	run <args>       runs an agy below this one, and waits for it
func (a *agyRun) do(verb, rest string) (string, error) {
	switch verb {
	case "prompt":
		return a.prompt(a.shows, rest)
	case "waits", "answer", "stop", "wakes":
		return a.goOn(a.shows, verb, rest)
	case "rewind":
		return "", a.rewinds(a.shows)
	case "agent":
		verb, rest, _ := strings.Cut(rest, " ")
		if verb == "prompt" {
			return a.tells(rest)
		}
		return a.goOn(a.child, verb, rest)
	case "clear":
		if err := a.leave(); err != nil {
			return "", err
		}
		return "", a.open(newAgyID(), true)
	case "open":
		if a.log == nil {
			if err := a.begin(); err != nil {
				return "", err
			}
		}
		return "", errors.Join(a.leave(), a.open(rest, false))
	case "quit":
		return "", syscall.Kill(os.Getpid(), syscall.SIGTERM)
	case "hook":
		event, id, _ := strings.Cut(rest, " ")
		return a.hook(event, id, id, "", nil)
	case "run":
		cmd := exec.Command(os.Args[0], strings.Fields(rest)...)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	return "", fmt.Errorf("no such verb: %q", verb)
}

// begin makes agy's folders and its log.
func (a *agyRun) begin() (err error) {
	for _, dir := range []string{"presence", "conversations", "log"} {
		if err := os.MkdirAll(a.path(dir), 0o700); err != nil {
			return err
		}
	}
	name := fmt.Sprintf("cli-%s_%d.log", time.Now().Format("20060102_150405"), os.Getpid())
	if a.log, err = os.OpenFile(a.path("log", name), os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600); err != nil {
		return err
	}
	a.says("main.go:10", fmt.Sprintf("Starting language server process with pid %d", os.Getpid()))
	a.says("main.go:11", "Language server version: "+agyIs())
	// Its start screen, drawn also before it opens one it was told to: with no conversation.
	a.says("manager.go:1634", "Full redraw completed (RerenderAll) for conversation  (epoch 0, items 1) in 0s")
	a.list, err = openAgyDB(a.path("conversation_summaries.db"), "summaries-1.6.4.sql")
	return err
}

// opens opens the conversation it was told to, and gives it your first prompt.
func (a *agyRun) opens() (err error) {
	if id, ok := a.args.one("--conversation", "--resume", "-r"); ok {
		// One it doesn't know is passed over, and the session begins with none.
		if _, err := os.Stat(a.path("conversations", id+".db")); err == nil {
			if err := a.open(id, false); err != nil {
				return err
			}
		}
	}
	if text, ok := a.args.one("-i", "--prompt-interactive"); ok {
		_, err = a.prompt(a.shows, text)
	}
	return err
}

// says writes a line in its log, as agy does.
func (a *agyRun) says(from, text string) {
	if a.log != nil {
		fmt.Fprintf(a.log, "I%s     282 %s] %s\n", time.Now().Format("0102 15:04:05.000000"), from, text)
	}
}

// open puts it on conversation id, a new one it makes where made is set. The first
// agy there gets its lock, and keeps it; one that comes to a conversation marks
// its unfinished steps canceled, and says so nowhere else.
func (a *agyRun) open(id string, made bool) error {
	lock, err := os.OpenFile(a.path("presence", id+".lock"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		lock.Close()
		lock = nil
		if err := appendLine(agyNotes(agyTwice), id); err != nil {
			return err
		}
	}
	a.lock, a.shows, a.child = lock, id, ""
	if err := a.openSteps(id); err != nil {
		return err
	}
	a.says("conversation_manager.go:2297", "Streaming conversation "+id)
	if made {
		return a.lists(id, "", "", false, "IDLE")
	}
	if _, err := a.dbs[id].Exec("UPDATE steps SET status = ? WHERE status IN (1, 2, 8, 9)", agyCanceled); err != nil {
		return err
	}
	return a.now(id, false, "IDLE")
}

func (a *agyRun) openSteps(id string) (err error) {
	a.dbs[id], err = openAgyDB(a.path("conversations", id+".db"), "conversation-1.6.4.sql")
	return err
}

// leave lets go of the conversation it is on.
func (a *agyRun) leave() error {
	var errs []error
	for id, db := range a.dbs {
		errs = append(errs, db.Close())
		delete(a.dbs, id)
	}
	if a.lock != nil {
		errs = append(errs, a.lock.Close())
	}
	a.lock, a.shows, a.child = nil, "", ""
	return errors.Join(errs...)
}

// prompt begins a turn in conversation id, or in a new one for "": with your
// prompt or, in a subagent, with the message its agent sends.
func (a *agyRun) prompt(id, text string) (string, error) {
	if id == "" {
		id = newAgyID()
		if err := a.open(id, true); err != nil {
			return "", err
		}
	}
	title := text
	if words := strings.Fields(text); len(words) > 4 {
		title = strings.Join(words[:4], " ")
	}
	at, err := a.last(id)
	if err != nil {
		return "", err
	}
	if id == a.child {
		err = a.hears(id, at+1, a.shows, text)
	} else {
		err = errors.Join(a.set(id, at+1, agyPrompt, agyDone, ""), a.writes(id, agyLine{
			Source: "USER_EXPLICIT", Type: "USER_INPUT", Status: "DONE",
			Content: "<USER_REQUEST>\n" + text + "\n</USER_REQUEST>\n<ADDITIONAL_METADATA>\nThe current local time is: " + time.Now().Format(time.RFC3339) + ".\n</ADDITIONAL_METADATA>",
		}))
	}
	if err = errors.Join(err, a.names(id, title), a.now(id, true, "RUNNING")); err != nil {
		return "", err
	}
	return a.calls(id, text)
}

// tells has the agent begin a subagent with text or, once it has one, give that
// one more to do.
func (a *agyRun) tells(text string) (string, error) {
	call, result := agyCall{"send_message", map[string]any{"Message": text, "Recipient": a.child}}, fmt.Sprintf("Message sent to %q.", a.child)
	if a.child == "" {
		a.child = newAgyID()
		if err := errors.Join(a.openSteps(a.child), a.lists(a.child, a.shows, "", false, "IDLE")); err != nil {
			return "", err
		}
		call = agyCall{"invoke_subagent", map[string]any{"Prompt": text, "Role": "Planted Role", "TypeName": "self"}}
		result = fmt.Sprintf("Created the following subagent:\n{\n  \"conversationId\":  %q\n}\nThe subagent will send you a message when it has completed its task or requires guidance.", a.child)
	}
	at, err := a.last(a.shows)
	if err = errors.Join(err, a.replies(a.shows, at, "", call), a.set(a.shows, at+1, agyTool, agyRunning, call.Name), a.returns(a.shows, at+1, agyDone, "DONE", result)); err != nil {
		return "", err
	}
	goesOn, err := a.calls(a.shows, "")
	begins, childErr := a.prompt(a.child, text)
	return goesOn + begins, errors.Join(err, childErr)
}

// rewinds takes back conversation id's last prompt and what came of it. Its
// transcript shows that only by the next prompt, which has the number of the one
// taken back.
func (a *agyRun) rewinds(id string) error {
	db := a.dbs[id]
	if db == nil {
		return errors.New("a rewind in no conversation")
	}
	_, err := db.Exec("DELETE FROM steps WHERE idx >= (SELECT max(idx) FROM steps WHERE step_type = ?)", agyPrompt)
	delete(a.newest, id)
	return errors.Join(err, a.now(id, false, "IDLE"))
}

// calls has the agent of conversation id call its model, and write its reply.
func (a *agyRun) calls(id, prompt string) (string, error) {
	out, err := a.hook("PreInvocation", id, a.shows, prompt, map[string]any{"invocationNum": a.invocations, "initialNumSteps": 1})
	a.invocations++
	at, lastErr := a.last(id)
	return out, errors.Join(err, lastErr, a.set(id, at+1, agyReply, agyWriting, ""))
}

// goOn has the turn of conversation id do verb.
func (a *agyRun) goOn(id, verb, rest string) (string, error) {
	at, err := a.last(id)
	if id == "" || err != nil {
		return "", fmt.Errorf("%s in no conversation: %w", verb, err)
	}
	if verb == "answer" {
		a.asking("")
	}
	switch verb + " " + rest {
	case "answer yes":
		result := agyRan
		if a.newest[id].tool == "ask_question" {
			result = "Duration: 1s\nA1: yes"
		}
		if err := a.returns(id, at, agyDone, "DONE", result); err != nil {
			return "", err
		}
		return a.calls(id, "")
	case "answer no":
		// agy's two records differ: canceled in its database, an error in its transcript.
		return "", errors.Join(a.returns(id, at, agyCanceled, "ERROR", agyRefused), a.now(id, false, "IDLE"))
	case "wakes ":
		task := fmt.Sprintf("%s/task-%d", id, at-1)
		if err := errors.Join(
			a.set(id, at-1, agyTool, agyDone, "run_command"),
			a.hears(id, at+1, task, fmt.Sprintf("Task id %q finished with result:\nDuration: 1s\n%s", task, agyRan)),
			a.now(id, true, "RUNNING"),
		); err != nil {
			return "", err
		}
		return a.calls(id, "")
	case "stop ", "stop left":
		left := rest == "left"
		if left {
			if err := a.leaves(id, at); err != nil {
				return "", err
			}
			at += 2
		}
		if err := errors.Join(a.replies(id, at, "planted reply"), a.now(id, left, "IDLE")); err != nil {
			return "", err
		}
		return a.hook("Stop", id, a.shows, "", map[string]any{"fullyIdle": !left, "terminationReason": "NO_TOOL_CALL", "error": ""})
	}
	if verb != "waits" {
		return "", fmt.Errorf("no such verb: %s %s", verb, rest)
	}
	tool, command, _ := strings.Cut(rest, " ")
	call := agyCall{tool, map[string]any{"CommandLine": command}}
	if tool == "ask_question" {
		call.Args = map[string]any{"questions": []map[string]any{{"question": "planted question", "options": []string{"yes", "no"}, "is_multi_select": false}}}
	}
	defer a.asking(id) // its step is there first
	return "", errors.Join(a.replies(id, at, "", call), a.set(id, at+1, agyTool, agyAwaiting, tool))
}

// leaves has the agent of conversation id, whose reply is step at, begin a command
// that runs on behind its turn. Its line says so, and none says of it that it
// ended: agy sends a message then.
func (a *agyRun) leaves(id string, at int) error {
	const command = "planted command"
	task := fmt.Sprintf("task-%d", at+1)
	log := a.path("brain", id, ".system_generated", "tasks", task+".log")
	return errors.Join(
		// Its output first, whole: attn looks for it once the line below names it.
		os.MkdirAll(filepath.Dir(log), 0o700),
		os.WriteFile(log, []byte("planted output\n"), 0o600),
		a.replies(id, at, "", agyCall{"run_command", map[string]any{"CommandLine": command, "WaitMsBeforeAsync": 500}}),
		a.set(id, at+1, agyTool, agyRunning, "run_command"),
		a.writes(id, agyLine{
			Source: "MODEL", Type: "GENERIC", Status: "RUNNING",
			Content: "Created At: " + time.Now().Format(time.RFC3339) + "\nTool is running as a background task with task id: " + id + "/" + task +
				"\nTask Description: " + command + "\nTask logs are available at: file://" + log,
		}),
	)
}

// agyRan is what a command that ran returned, and agyRefused why one you said no to
// didn't run.
const (
	agyRan     = "Command exited with code 0.\n\nplanted output"
	agyRefused = "permission check failed for unsandboxed \"planted command\": user denied permission to run command:\nplanted command\n" +
		"Do not attempt to circumvent this denial by rephrasing the command. Proceed without performing this action."
)

// replies ends step at of conversation id, the model's reply, with text and calls.
func (a *agyRun) replies(id string, at int, text string, calls ...agyCall) error {
	return errors.Join(a.set(id, at, agyReply, agyDone, ""), a.writes(id, agyLine{
		Source: "MODEL", Type: "PLANNER_RESPONSE", Status: "DONE", Content: text, Calls: calls,
		Model: a.model(), Input: 10, CacheRead: 20, Output: 3, Response: newAgyID(),
	}))
}

// model is what its replies come from, in the word a transcript has: what --model names,
// by that word or by the label you see, or else agy's default, whatever the conversation
// had before.
func (a *agyRun) model() string {
	name, ok := a.args.one("--model")
	if !ok {
		return "gemini-4-hydrogen-low"
	}
	return strings.ToLower(strings.NewReplacer(" ", "-", "(", "", ")", "").Replace(name))
}

// returns ends step at of conversation id, a call, with its result or, where word is
// ERROR, with why it failed: status in agy's database, word in its transcript.
func (a *agyRun) returns(id string, at, status int, word, result string) error {
	l := agyLine{Source: "MODEL", Type: "GENERIC", Status: word}
	if word == "ERROR" {
		l.Error, result = result, "Encountered error in step execution: "+result
	}
	l.Content = "Created At: " + a.newest[id].at.Format(time.RFC3339) + "\nCompleted At: " + time.Now().Format(time.RFC3339) + "\n" + result
	return errors.Join(a.set(id, at, agyTool, status, ""), a.writes(id, l))
}

// hears has step at of conversation id be a message from another: an agent, or a
// command left running.
func (a *agyRun) hears(id string, at int, sender, text string) error {
	return errors.Join(a.set(id, at, agySystem, agyDone, ""), a.writes(id, agyLine{
		Source: "SYSTEM", Type: "SYSTEM_MESSAGE", Status: "DONE",
		Content: "The following is a <SYSTEM_MESSAGE> not actually sent by the user. It is provided by the system as important information to pay attention to.\n\n<SYSTEM_MESSAGE>\n" +
			"[Message] timestamp=" + time.Now().UTC().Format(time.RFC3339) + " sender=" + sender + " priority=MESSAGE_PRIORITY_HIGH content=" + text + "\n</SYSTEM_MESSAGE>",
	}))
}

// agyLine is a line of a transcript: a step, once it ended.
type agyLine struct {
	Step      int       `json:"step_index"`
	Source    string    `json:"source"`
	Type      string    `json:"type"`
	Status    string    `json:"status"`
	Error     string    `json:"error,omitempty"`
	CreatedAt string    `json:"created_at"`
	Model     string    `json:"model,omitempty"`
	Input     int       `json:"input_tokens,omitempty"`
	CacheRead int       `json:"cache_read_tokens,omitempty"`
	Output    int       `json:"output_tokens,omitempty"`
	Response  string    `json:"response_id,omitempty"`
	Calls     []agyCall `json:"tool_calls,omitempty"`
	Content   string    `json:"content,omitempty"`
}

type agyCall struct {
	Name string         `json:"name"`
	Args map[string]any `json:"args"`
}

// writes adds l to conversation id's transcript, as the step it is at.
func (a *agyRun) writes(id string, l agyLine) error {
	l.Step, l.CreatedAt = a.newest[id].idx, a.newest[id].at.UTC().Format(time.RFC3339)
	b, err := json.Marshal(l)
	if err != nil {
		return err
	}
	path := a.path("brain", id, ".system_generated", "logs", "transcript_full.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(append(b, '\n'))
	return errors.Join(err, f.Close())
}

// set writes step idx of conversation id: its row, and the payload, whose history
// says when it came to status. tool is the tool it calls, "" for none.
func (a *agyRun) set(id string, idx, kind, status int, tool string) error {
	db := a.dbs[id]
	if db == nil {
		return fmt.Errorf("conversation %s isn't open", id)
	}
	now := time.Now()
	if a.newest[id].idx != idx || a.newest[id].at.IsZero() {
		a.newest[id] = agyStep{idx: idx, tool: tool, at: now}
	}
	meta := agyTime(1, now)
	if tool != "" {
		meta = append(meta, agyMessage(4, agyMessage(1, []byte("call_1")), agyMessage(2, []byte(tool)), agyMessage(3, []byte(`{"CommandLine":"planted arguments"}`)))...)
	}
	meta = append(meta, agyMessage(26, agyMessage(1, agyNumber(1, status), agyTime(2, now)))...)
	payload := slices.Concat(agyNumber(1, kind), agyNumber(4, status), agyMessage(5, meta))
	_, err := db.Exec("INSERT OR REPLACE INTO steps (idx, step_type, status, step_payload) VALUES (?, ?, ?, ?)", idx, kind, status, payload)
	return err
}

// last is the number of conversation id's newest step, -1 before any.
func (a *agyRun) last(id string) (idx int, err error) {
	db := a.dbs[id]
	if db == nil {
		return 0, fmt.Errorf("conversation %q isn't open", id)
	}
	err = db.QueryRow("SELECT coalesce(max(idx), -1) FROM steps").Scan(&idx)
	return idx, err
}

// lists puts conversation id in agy's list.
func (a *agyRun) lists(id, parent, title string, busy bool, status string) error {
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	folders, err := json.Marshal([]string{"file://" + cwd})
	if err != nil {
		return err
	}
	_, err = a.list.Exec(`INSERT INTO conversation_summaries
		(conversation_id, parent_conversation_id, title, preview, status, not_fully_idle, workspace_uris, last_modified_time, last_user_input_time)
		VALUES (?, ?, ?, 'planted preview', ?, ?, ?, ?, ?)`, id, parent, title, "CASCADE_RUN_STATUS_"+status, busy, string(folders), agyListed(), agyListed())
	return err
}

func (a *agyRun) names(id, title string) error {
	_, err := a.list.Exec("UPDATE conversation_summaries SET title = ? WHERE conversation_id = ? AND title = ''", title, id)
	return err
}

// now is what agy's list says conversation id is doing.
func (a *agyRun) now(id string, busy bool, status string) error {
	_, err := a.list.Exec("UPDATE conversation_summaries SET status = ?, not_fully_idle = ?, last_modified_time = ? WHERE conversation_id = ?",
		"CASCADE_RUN_STATUS_"+status, busy, agyListed(), id)
	return err
}

func agyListed() string { return time.Now().Format("2006-01-02 15:04:05.999999-07:00") }

// print is agy -p: one prompt, answered at once, in a conversation of its own or
// the one it is told, and the hooks of that turn.
func (a *agyRun) print(text string) error {
	id, ok := a.args.one("--conversation", "--resume", "-r")
	if !ok {
		id = newAgyID()
	}
	begun, err := a.hook("PreInvocation", id, id, text, map[string]any{"invocationNum": 0})
	ended, stopErr := a.hook("Stop", id, id, text, map[string]any{"fullyIdle": true})
	fmt.Print(begun, ended)
	return errors.Join(err, stopErr)
}

// hook runs what each plugin in agy's home has for event, one after another, with
// agy's input for conversation id under root. It fails where one of them fails, or
// answers no JSON, and returns the answers that aren't {}.
func (a *agyRun) hook(event, id, root, prompt string, more map[string]any) (string, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	input := map[string]any{
		"hookEventName": event, "conversationId": id, "rootConversationId": root, "cwd": cwd, "workspacePaths": []string{cwd},
		"lastUserInput": prompt, "modelName": a.model(), "transcriptPath": a.path("brain", id, ".system_generated", "logs", "transcript_full.jsonl"),
	}
	maps.Copy(input, more)
	b, err := json.Marshal(input)
	if err != nil {
		return "", err
	}
	commands, err := agyHooks(a.home, event)
	if err != nil {
		return "", err
	}
	var said strings.Builder
	for _, command := range commands {
		cmd := exec.Command("/bin/sh", "-c", command)
		cmd.Stdin = bytes.NewReader(b)
		cmd.Env = append(os.Environ(), "ANTIGRAVITY_CONVERSATION_ID="+id, "ANTIGRAVITY_CSRF_TOKEN=planted-token")
		out, err := cmd.CombinedOutput()
		if err != nil {
			return string(out), err
		}
		if !json.Valid(out) {
			return string(out), errors.New("a hook answered no JSON")
		}
		if answer := string(bytes.TrimSpace(out)); answer != "{}" {
			said.WriteString(answer)
		}
	}
	return said.String(), nil
}

// agyHooks are the commands the plugins in agy's home have for event, but for
// those you turned off.
func agyHooks(home, event string) ([]string, error) {
	var config struct {
		Plugins map[string]struct{ Enabled *bool }
	}
	if b, err := os.ReadFile(filepath.Join(home, "config", "config.json")); err == nil {
		if err := json.Unmarshal(b, &config); err != nil {
			return nil, err
		}
	}
	files, err := filepath.Glob(filepath.Join(home, "config", "plugins", "*", "hooks.json"))
	if err != nil {
		return nil, err
	}
	var commands []string
	for _, file := range files {
		if on := config.Plugins[filepath.Base(filepath.Dir(file))].Enabled; on != nil && !*on {
			continue
		}
		b, err := os.ReadFile(file)
		if err != nil {
			return nil, err
		}
		var sets map[string]map[string]json.RawMessage
		if err := json.Unmarshal(b, &sets); err != nil {
			return nil, err
		}
		for _, set := range sets {
			var hooks []struct{ Type, Command string }
			if len(set[event]) == 0 || string(set["enabled"]) == "false" {
				continue
			}
			if err := json.Unmarshal(set[event], &hooks); err != nil {
				return nil, err
			}
			for _, h := range hooks {
				commands = append(commands, h.Command)
			}
		}
	}
	return commands, nil
}

// openAgyDB opens the database at path as agy does, made from schema, one of the
// adapter's fixtures, where there is none.
func openAgyDB(path, schema string) (*sql.DB, error) {
	_, missing := os.Stat(path)
	db, err := sql.Open("sqlite", path+"?_pragma=journal_mode(wal)&_pragma=busy_timeout(5000)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if missing == nil {
		return db, db.Ping()
	}
	text, err := os.ReadFile(filepath.Join(cmp.Or(os.Getenv(agySchemasEnv), agyOnAHost()), schema))
	if err == nil {
		_, err = db.Exec("BEGIN IMMEDIATE;" + string(text) + "COMMIT;")
	}
	return db, err
}

// agySchemasEnv names the folder of agy's database schemas, for a fake agy that
// runs in another.
const agySchemasEnv = "FAKE_AGY_SCHEMAS"

func newAgyID() string {
	n := time.Now().UnixNano()
	return fmt.Sprintf("%08x-0000-4000-8000-%012x", uint32(os.Getpid()), n&0xffffffffffff)
}

// The parts of agy's payloads, which are protobuf messages.
func agyNumber(field, v int) []byte {
	return binary.AppendUvarint(binary.AppendUvarint(nil, uint64(field)<<3), uint64(v))
}

func agyMessage(field int, parts ...[]byte) []byte {
	body := slices.Concat(parts...)
	b := binary.AppendUvarint(nil, uint64(field)<<3|2)
	return append(binary.AppendUvarint(b, uint64(len(body))), body...)
}

func agyTime(field int, t time.Time) []byte {
	return agyMessage(field, agyNumber(1, int(t.Unix())), agyNumber(2, t.Nanosecond()))
}
