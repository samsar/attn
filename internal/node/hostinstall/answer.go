package hostinstall

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node/nodelog"
	"github.com/samsar/attn/internal/textutil"
)

// A host's answers are untrusted: each key one the script says, once
// (has, once per build), each value by its pattern, JSON into fixed types.
var (
	word    = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)
	digits  = regexp.MustCompile(`^[0-9]{1,10}$`)
	flag    = regexp.MustCompile(`^1$`)
	absPath = regexp.MustCompile(`^/[^\x00-\x1f]*$`)
	anyPath = regexp.MustCompile(`^[^\x00-\x1f]*$`)
	nodeID  = regexp.MustCompile(`^n-[0-9a-f]{12}$`)
	attnID  = regexp.MustCompile(`^c-[0-9a-f]{12}$`)
	runID   = regexp.MustCompile(`^r-[0-9a-f]{12}$`)
	name16  = regexp.MustCompile(`^[0-9a-f]{16}$`)
	hexHash = regexp.MustCompile(`^[0-9a-f]{64}$`)
	jsonish = regexp.MustCompile(`^\{[^\x00-\x1f]*\}$`)
	dfLine  = regexp.MustCompile(`^[^\x00-\x1f]+$`)
	tmuxV   = regexp.MustCompile(`^(tmux [0-9a-z.-]{1,16})?$`)
	spaced  = regexp.MustCompile(`^ *[0-9]{1,6}$`)
)

// userName is an account's name as a directory service may give it
// (dev@corp.example): shown, and named in a command for you to run there,
// never run by attn.
var userName = regexp.MustCompile(`^[^\x00-\x20\x7f/:]{1,256}$`)

// maxValue caps each value a host answers: a path, or a file of attn's.
const maxValue = 4096

// errAnswer means a host answered in a way attn doesn't read.
var errAnswer = errors.New("the host's answer isn't one attn reads")

// answer is a script's key=value lines.
type answer map[string][]string

// readAnswer reads out's key=value lines by keys' patterns; a key in many
// may come more than once.
func readAnswer(out []byte, keys map[string]*regexp.Regexp, many ...string) (answer, error) {
	a := answer{}
	for i, line := range strings.Split(strings.TrimSuffix(string(out), "\n"), "\n") {
		if line == "" {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		pattern, known := keys[key]
		switch {
		case !ok || !known:
			return nil, fmt.Errorf("%w: line %d says %q", errAnswer, i+1, clean(key))
		case len(a[key]) > 0 && !slices.Contains(many, key):
			return nil, fmt.Errorf("%w: it gives %s twice", errAnswer, key)
		case len(value) > maxValue || strings.ContainsFunc(value, unicode.IsControl) || !pattern.MatchString(value):
			return nil, fmt.Errorf("%w: its %s is %q", errAnswer, key, clean(value))
		}
		a[key] = append(a[key], value)
	}
	return a, nil
}

func (a answer) get(key string) string {
	if v := a[key]; len(v) > 0 {
		return v[0]
	}
	return ""
}

func (a answer) is(key string) bool { return a.get(key) == "1" }

// clean cuts what a host said to a short line fit to show.
func clean(s string) string { return textutil.Clean(s, 64) }

// strictJSON decodes one JSON value into v, refusing unknown fields and
// anything after it: for what this build of attn said.
func strictJSON(b []byte, v any) error {
	return decodeJSON(b, v, true)
}

// fileJSON decodes one JSON value into v, refusing anything after it, and
// ignoring fields v doesn't have: for a file on the host that another
// build of attn may have written. The caller checks each field it keeps.
func fileJSON(b []byte, v any) error {
	return decodeJSON(b, v, false)
}

func decodeJSON(b []byte, v any, strict bool) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	if strict {
		dec.DisallowUnknownFields()
	}
	if err := dec.Decode(v); err != nil {
		return err
	}
	if dec.More() {
		return errors.New("more after the value")
	}
	return nil
}

// Lingering, as install.json records it: attn turned it on, it was on
// already (theirs), or it is off.
const (
	LingerAttn   = "attn"
	LingerTheirs = "theirs"
	LingerOff    = "off"
)

// Hooks, as install.json records them for each harness: attn put its hooks in
// Claude's settings there, or its plugin in OpenCode, they were there already
// as someone else's (theirs), or attn put none (off).
const (
	HooksAttn   = "attn"
	HooksTheirs = "theirs"
	HooksOff    = "off"
)

// Record is node/install.json: what attn did on the host, beyond its home.
// Build is the current build's SHA-256, Previous the name of the one
// before (its directory under builds/); By is the attn that installed it.
// Hooks is how attn's hooks stand in Claude's settings file there,
// Settings (empty until attn node hooks first ran), and Plugin how its plugin
// stands in OpenCode's config folder there, PluginIn (empty until attn put it
// in, or found another's). Harnesses is how they stand in each other harness
// attn put them in, by its id. HooksOf and SetHooks read and write any
// harness's.
type Record struct {
	Build    string    `json:"build"`
	Previous string    `json:"previous,omitempty"`
	At       time.Time `json:"at"`
	By       string    `json:"by"`
	Linger   string    `json:"linger"`
	Hooks    string    `json:"hooks,omitempty"`
	Settings string    `json:"settings,omitempty"`
	Plugin   string    `json:"plugin,omitempty"`
	PluginIn string    `json:"plugin_in,omitempty"`

	Harnesses map[string]HooksRecord `json:"harnesses,omitempty"`
}

// HooksRecord is how attn's hooks stand in one harness (HooksAttn,
// HooksTheirs or HooksOff; "" where attn has never put any), and the file or
// folder they are in.
type HooksRecord struct {
	Hooks string `json:"hooks"`
	In    string `json:"in,omitempty"`
}

// OwnFields are the harnesses with fields of their own in install.json and in
// attn node hooks' answer, which attns that know no other harness read. Every
// other is in their harnesses.
var OwnFields = []string{model.HarnessClaude, model.HarnessOpenCode}

// Recorded are the harnesses r can say how attn's hooks stand in: OwnFields,
// then each other it holds.
func (r Record) Recorded() []string {
	return slices.Concat(OwnFields, slices.Sorted(maps.Keys(r.Harnesses)))
}

// HooksOf is how attn's hooks stand in harness.
func (r Record) HooksOf(harness string) HooksRecord {
	switch harness {
	case model.HarnessClaude:
		return HooksRecord{Hooks: r.Hooks, In: r.Settings}
	case model.HarnessOpenCode:
		return HooksRecord{Hooks: r.Plugin, In: r.PluginIn}
	}
	return r.Harnesses[harness]
}

// SetHooks records how attn's hooks stand in harness.
func (r *Record) SetHooks(harness string, h HooksRecord) {
	switch harness {
	case model.HarnessClaude:
		r.Hooks, r.Settings = h.Hooks, h.In
		return
	case model.HarnessOpenCode:
		r.Plugin, r.PluginIn = h.Hooks, h.In
		return
	}
	harnesses := map[string]HooksRecord{harness: h}
	for id, was := range r.Harnesses {
		if id != harness {
			harnesses[id] = was
		}
	}
	r.Harnesses = harnesses
}

// valid checks each of r's fields by its pattern.
func (r Record) valid() error {
	switch {
	case !hexHash.MatchString(r.Build):
		return errors.New("its build isn't a SHA-256")
	case r.Previous != "" && !name16.MatchString(r.Previous):
		return errors.New("its previous build isn't a build's name")
	case !attnID.MatchString(r.By):
		return errors.New("it names no attn")
	case r.Linger != LingerAttn && r.Linger != LingerTheirs && r.Linger != LingerOff:
		return fmt.Errorf("lingering %q isn't attn, theirs or off", clean(r.Linger))
	case r.Hooks != "" && !hooksStand(r.Hooks):
		return fmt.Errorf("hooks %q isn't attn, theirs or off", clean(r.Hooks))
	case r.Settings != "" && !absPath.MatchString(r.Settings):
		return errors.New("its settings file isn't an absolute path")
	case r.Plugin != "" && !hooksStand(r.Plugin):
		return fmt.Errorf("plugin %q isn't attn, theirs or off", clean(r.Plugin))
	case r.PluginIn != "" && !absPath.MatchString(r.PluginIn):
		return errors.New("its plugin's folder isn't an absolute path")
	}
	for id, h := range r.Harnesses {
		switch {
		case !word.MatchString(id):
			return fmt.Errorf("%q isn't a harness", clean(id))
		case !hooksStand(h.Hooks):
			return fmt.Errorf("%s's hooks %q isn't attn, theirs or off", id, clean(h.Hooks))
		case !absPath.MatchString(h.In):
			return fmt.Errorf("where %s's hooks are isn't an absolute path", id)
		}
	}
	return nil
}

// hooksStand reports whether s is a way hooks stand.
func hooksStand(s string) bool { return s == HooksAttn || s == HooksTheirs || s == HooksOff }

// HookedAll is attn node hooks' answer: how it left Claude's hooks, and
// OpenCode's, nil where OpenCode isn't there or wasn't asked about. Harnesses
// is any other harness's, by its id, where it is there and was asked about: an
// attn that knows no such harness would refuse the answer.
type HookedAll struct {
	Hooked
	OpenCode  *Hooked           `json:"opencode,omitempty"`
	Harnesses map[string]Hooked `json:"harnesses,omitempty"`
}

// Of is harness's part of h, nil where it has none.
func (h HookedAll) Of(harness string) *Hooked {
	switch harness {
	case model.HarnessClaude:
		return &h.Hooked
	case model.HarnessOpenCode:
		return h.OpenCode
	}
	if one, ok := h.Harnesses[harness]; ok {
		return &one
	}
	return nil
}

// Set makes one harness's part of h.
func (h *HookedAll) Set(harness string, one Hooked) {
	switch harness {
	case model.HarnessClaude:
		h.Hooked = one
	case model.HarnessOpenCode:
		h.OpenCode = &one
	default:
		if h.Harnesses == nil {
			h.Harnesses = map[string]Hooked{}
		}
		h.Harnesses[harness] = one
	}
}

// valid checks each part of h, as a host's answer.
func (h HookedAll) valid() error {
	if err := h.Hooked.valid(); err != nil {
		return err
	}
	if h.OpenCode != nil {
		if err := h.OpenCode.valid(); err != nil {
			return fmt.Errorf("OpenCode's: %w", err)
		}
	}
	for id, one := range h.Harnesses {
		if !word.MatchString(id) {
			return fmt.Errorf("%q isn't a harness", clean(id))
		}
		if err := one.valid(); err != nil {
			return fmt.Errorf("%s's: %w", id, err)
		}
	}
	return nil
}

// Hooked is how attn node hooks left one harness's hooks there: whether it
// changed them, the file they are in (Claude's settings, or attn's plugin's
// folder in OpenCode), the copy it kept of it first, and how they stand in it
// now (HooksAttn, HooksTheirs or HooksOff).
type Hooked struct {
	Changed bool   `json:"changed"`
	Path    string `json:"path"`
	Backup  string `json:"backup,omitempty"`
	Hooks   string `json:"hooks"`
}

// valid checks each of h's fields by its pattern, as a host's answer.
func (h Hooked) valid() error {
	switch {
	case !absPath.MatchString(h.Path) || len(h.Path) > maxValue:
		return errors.New("its hooks' file isn't an absolute path")
	case h.Backup != "" && (!absPath.MatchString(h.Backup) || len(h.Backup) > maxValue):
		return errors.New("its backup isn't an absolute path")
	case !hooksStand(h.Hooks):
		return fmt.Errorf("hooks %q isn't attn, theirs or off", clean(h.Hooks))
	}
	return nil
}

// Installed is attn node install's answer: what it changed, how the node
// will be kept, lingering, and a node it left running as not one of the
// home's builds (Left, its pid; 0 for none).
type Installed struct {
	Changed []string       `json:"changed"`
	Kept    model.HostKept `json:"kept"`
	Linger  string         `json:"linger"`
	Left    int            `json:"left,omitempty"`
}

// Kinds of ~/.attn the probe tells apart.
const (
	HomeAbsent  = "absent"
	HomeAttn    = "attn"
	HomeForeign = "foreign"
	HomeSymlink = "symlink"
)

// Probe is what a host is, and what its ~/.attn holds.
type Probe struct {
	// OS and Arch are uname's (Linux, x86_64); GOArch is Go's name for
	// Arch, "" for one attn has no build for.
	OS, Arch, GOArch string
	UID, User        string
	Home, Shell      string
	// Attn is what ~/.attn is: HomeAbsent, HomeAttn, HomeForeign or
	// HomeSymlink. The rest of its fields are read only from attn's.
	Attn string
	// Daemon reports a daemon's attn.db there.
	Daemon bool
	// Record is node/install.json, nil for none; Node is node/id; Follows
	// the attn the node's log follows (see Owner); Current what bin/attn
	// names.
	Record  *Record
	Node    string
	Follows string
	Current string
	// SizeKiB is how much ~/.attn holds; Sessions how many sessions attn's
	// tmux there holds, and Runs those of attn's runs, by run id, unless
	// Unlisted says it runs but wouldn't list them; Has the builds there, of
	// those asked about, that hash right.
	SizeKiB  int64
	Sessions int
	Runs     []string
	Unlisted bool
	Has      []string
	// FreeKiB is free space in the home; Sum the hash tool (sha256sum,
	// shasum, or ""); Gzip whether gzip is there.
	FreeKiB int64
	Sum     string
	Gzip    bool
	// Linger, Manager and SystemdRun: whether the user's systemd manager
	// lingers, answers on its private socket, and systemd-run is there.
	Linger, Manager, SystemdRun bool
	// Tmux and TmuxVersion: the tmux on PATH there, and tmux -V's version.
	Tmux, TmuxVersion string
}

// Owner is the attn whose node the host runs: the one its log follows,
// else, while no attn has acknowledged the log, the one that installed it;
// "" for none.
func (p Probe) Owner() string {
	switch {
	case p.Follows != "":
		return p.Follows
	case p.Record != nil:
		return p.Record.By
	}
	return ""
}

// probeKeys are the probe's keys and their patterns.
var probeKeys = map[string]*regexp.Regexp{
	"os": word, "arch": word, "uid": digits, "user": userName, "home": absPath, "shell": anyPath,
	"attn": regexp.MustCompile(`^(absent|attn|foreign|symlink)$`), "daemon": flag, "install": jsonish, "node": nodeID,
	"log": jsonish, "current": anyPath, "size": digits, "sessions": spaced, "run": runID, "unlisted": flag, "has": name16, "df": dfLine,
	"sum": regexp.MustCompile(`^(sha256sum|shasum)$`), "gzip": flag, "linger": flag, "manager": flag, "systemd_run": flag,
	"tmux": absPath, "tmux_version": tmuxV,
}

// goArch is Go's name for each architecture attn has a Linux build for.
var goArch = map[string]string{"x86_64": "amd64", "aarch64": "arm64"}

// readProbe reads the probe's answer.
func readProbe(out []byte) (Probe, error) {
	a, err := readAnswer(out, probeKeys, "has", "run")
	if err != nil {
		return Probe{}, err
	}
	p := Probe{
		OS: a.get("os"), Arch: a.get("arch"), UID: a.get("uid"), User: a.get("user"), Home: a.get("home"), Shell: a.get("shell"),
		Attn: a.get("attn"), Daemon: a.is("daemon"), Node: a.get("node"), Current: a.get("current"), Runs: a["run"], Unlisted: a.is("unlisted"), Has: a["has"],
		Sum: a.get("sum"), Gzip: a.is("gzip"), Linger: a.is("linger"), Manager: a.is("manager"), SystemdRun: a.is("systemd_run"),
		Tmux: a.get("tmux"), TmuxVersion: strings.TrimPrefix(a.get("tmux_version"), "tmux "),
	}
	p.GOArch = goArch[p.Arch]
	if p.OS == "" || p.Arch == "" || p.Attn == "" || p.Home == "" {
		return Probe{}, fmt.Errorf("%w: it leaves out what the host is", errAnswer)
	}
	if s := a.get("sessions"); s != "" {
		p.Sessions, _ = strconv.Atoi(strings.TrimSpace(s)) // the pattern holds digits
	}
	if s := a.get("size"); s != "" {
		p.SizeKiB, _ = strconv.ParseInt(s, 10, 64) // the pattern holds digits
	}
	if p.FreeKiB, err = freeKiB(a.get("df")); err != nil {
		return Probe{}, err
	}
	if s := a.get("install"); s != "" {
		var r Record
		if err := fileJSON([]byte(s), &r); err != nil {
			return Probe{}, fmt.Errorf("%w: its install.json: %w", errAnswer, err)
		}
		if err := r.valid(); err != nil {
			return Probe{}, fmt.Errorf("%w: its install.json: %w", errAnswer, err)
		}
		p.Record = &r
	}
	if s := a.get("log"); s != "" {
		var m nodelog.Meta
		if err := fileJSON([]byte(s), &m); err != nil {
			return Probe{}, fmt.Errorf("%w: its node's log.json: %w", errAnswer, err)
		}
		if m.Follows != "" && !attnID.MatchString(m.Follows) {
			return Probe{}, fmt.Errorf("%w: its node's log follows %q", errAnswer, clean(m.Follows))
		}
		p.Follows = m.Follows
	}
	return p, nil
}

// freeKiB reads the available KiB from df -Pk's line for the home.
func freeKiB(line string) (int64, error) {
	fields := strings.Fields(line)
	if len(fields) < 4 {
		return 0, fmt.Errorf("%w: df says %q", errAnswer, clean(line))
	}
	n, err := strconv.ParseInt(fields[3], 10, 64)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("%w: df says %q", errAnswer, clean(line))
	}
	return n, nil
}
