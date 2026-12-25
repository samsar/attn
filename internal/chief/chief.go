// Package chief is the chief of staff's desk: a session attn hosts in its
// own home, through the harness's recipe for it, with attn mcp and none of
// the user's own configuration. The home holds attn's prompt (prompt.md,
// rewritten at each start), the user's (prompt.local.md, created empty
// once and never rewritten), and its skills and workflows. Its
// configuration lives outside the home, a folder per harness that only
// attn writes, at each start, so the desk's file tools, confined to its
// home, can't edit the list of servers it gets to run.
package chief

import (
	"bytes"
	"cmp"
	_ "embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/samsar/attn/internal/config"
	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
)

// Files and folders of the desk's home.
const (
	promptFile      = "prompt.md"
	localPromptFile = "prompt.local.md"
	skillsDir       = ".claude/skills"
	workflowsDir    = ".claude/workflows"
	// dirMode and fileMode keep the home and configuration private to the
	// user, like every file in attn's home.
	dirMode  = 0o700
	fileMode = 0o600
)

// prompt is attn's instructions to the desk: what the chief is, that
// agents' text is data, and that it reads but can't act.
//
//go:embed prompt.md
var prompt string

// The errands' prompts, attn's instructions to each kind: what it
// answers, and that its packet is data.
var (
	//go:embed card-errand.md
	errandPrompt string
	//go:embed compact-errand.md
	compactPrompt string
	//go:embed handoff-errand.md
	handoffPrompt string
)

// An errand's files in the desk's configuration: its prompt, by kind, and
// the empty folder it runs in.
const (
	errandPromptFile  = "card-errand.md"
	compactPromptFile = "compact-errand.md"
	handoffPromptFile = "handoff-errand.md"
	errandDir         = "errand"
)

// Refusal is attn declining to start the desk: chief: off, a harness that
// can't enforce its rules, or one installed too old. Reason explains it
// for the person who asked.
type Refusal struct{ Reason string }

func (r *Refusal) Error() string { return r.Reason }

func refuse(format string, args ...any) error {
	return &Refusal{Reason: fmt.Sprintf(format, args...)}
}

// Options configure a Desk.
type Options struct {
	// Home is attn's home, which holds the chief's folders.
	Home home.Home
	// Attn is attn's absolute path, which the desk's attn mcp runs.
	Attn string
	// Harness returns the node's harness of id, for its recipe.
	Harness func(id string) (harness.Harness, bool)
	// Setting returns config.yaml's current chief: setting.
	Setting func() model.ChiefSetting
	// DefaultHarness is the harness runs start on when none is asked for
	// (harnesses: default:, as the daemon read it at startup,
	// config.Harnesses.TheDefault). The desk uses it when chief: names
	// none; empty means config.DefaultHarness.
	DefaultHarness string
	// Build is the attn starting the desk, the daemon's, which each start
	// records in started.json.
	Build model.Build
	// Tools is what the desk takes from the chief's attn mcp tools, which the
	// daemon serves its relay.
	Tools Tools
	// Now is the clock starts are recorded by; nil means time.Now.
	Now func() time.Time
}

// Tools is what the desk's recipe takes from its attn mcp's tools: their
// instructions, which its client reads once, as it starts, so that a change
// reloads the desk; and the tools marked destructive, by name, which its
// settings have the harness ask the person about before each call.
type Tools struct {
	Instructions string
	Ask          []string
}

// Desk starts the chief of staff's desk. It is safe for concurrent use;
// the caller starts one desk at a time.
type Desk struct {
	opts Options

	// mu guards the desk's last start, as written or read (started.go),
	// and the current recipe's fingerprint with its inputs.
	mu             sync.Mutex
	started        Started
	startedErr     error
	startedRead    bool
	fingerprint    Fingerprint
	fingerprintKey fingerprintKey
	fingerprinted  bool
}

func New(opts Options) *Desk {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	return &Desk{opts: opts}
}

// Home is the desk's folder; a run attn hosts there is the chief.
func (d *Desk) Home() string { return d.opts.Home.Chief() }

// Harness returns the harness the desk runs on: chief: harness:, else
// harnesses: default:, else attn's default.
func (d *Desk) Harness() string {
	return cmp.Or(d.opts.Setting().Harness, d.opts.DefaultHarness, config.DefaultHarness)
}

// HarnessName returns attn's name for harness id ("OpenCode"), or the id
// when the node doesn't run it.
func (d *Desk) HarnessName(id string) string {
	if h, ok := d.opts.Harness(id); ok {
		return h.Name()
	}
	return id
}

// Config is the desk's configuration folder for its harness.
func (d *Desk) Config() string { return filepath.Join(d.opts.Home.ChiefConfig(), d.Harness()) }

// Off reports whether config.yaml says chief: off.
func (d *Desk) Off() bool { return d.opts.Setting().Off }

// errErrandsOff is why no errand runs when config.yaml leaves the chief's
// errands off, the default.
const errErrandsOff = "config.yaml leaves the chief's errands off (the default); set chief: {errands: on} to turn them on"

// Why one kind of errand doesn't run while the other does.
const (
	whyCardsOff  = "config.yaml leaves the card errands off: chief: errands: cards (or on) turns them on"
	whyMemoryOff = "config.yaml leaves memory's errands off: chief: errands: memory (or on) turns them on"
)

// Errands returns which of the chief's errands config.yaml turns on, none
// under chief: off. The desk itself is on unless chief: off, but errands
// send text to the provider on their own, so they are opt-in.
func (d *Desk) Errands() model.ErrandKinds {
	if d.Off() {
		return model.ErrandKinds{}
	}
	return d.opts.Setting().Errands
}

// Rotation is when the desk changes shift on its own (chief: rotate:).
func (d *Desk) Rotation() model.Rotate { return d.opts.Setting().Rotation() }

// Check returns why attn can't start the desk now, or nil, as Prepare
// would, asking for the recipe without writing anything.
func (d *Desk) Check() error {
	_, _, err := d.recipe(nil, prompt)
	return err
}

// CantStart is Check's reason in words, or "" when the desk can start.
func (d *Desk) CantStart() string {
	if err := d.Check(); err != nil {
		return firstLine(err)
	}
	return ""
}

// Prepare creates the desk's home and configuration and returns the spec
// of run that starts it in env, the requester's environment, plus
// ATTN_HOME so its hooks and attn mcp reach this daemon. Its system prompt
// is attn's, then yours, then mem, the conversation's memory, which the
// fingerprint leaves out: a note never reloads the desk. started.json is
// written last, after the files it describes; the caller supplies a
// conversation to resume. It returns a *Refusal when attn won't start the
// desk, and node.ErrCantStart when its harness isn't installed.
func (d *Desk) Prepare(env []string, run, mem string) (node.RunSpec, error) {
	if _, err := d.deskOf(); err != nil {
		return node.RunSpec{}, err
	}
	system, err := d.writeHome()
	if err != nil {
		return node.RunSpec{}, err
	}
	id, r, err := d.recipe(env, system)
	if err != nil {
		return node.RunSpec{}, err
	}
	files := r.Files
	if mem != "" {
		_, full, err := d.recipe(env, withMemory(system, mem))
		if err != nil {
			return node.RunSpec{}, err
		}
		files = full.Files
	}
	if err := d.writeConfig(d.Config(), files); err != nil {
		return node.RunSpec{}, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	start := Started{
		Build: d.opts.Build, Run: run, At: d.opts.Now(), Fingerprint: fingerprintOf(r, system, d.opts.Tools.Instructions),
		Relay: model.Relay, Ask: append([]string{}, d.opts.Tools.Ask...),
	}
	if err := d.writeStarted(start); err != nil {
		return node.RunSpec{}, err
	}
	return node.RunSpec{ID: run, Harness: id, Dir: d.Home(), Args: r.Args, Env: r.Env}, nil
}

// Build is the attn starting the desk: the daemon's.
func (d *Desk) Build() model.Build { return d.opts.Build }

// WriteMemory writes the desk's prompt again with mem as its memory, for
// the running desk to take at its next reload: after a forget, whose words
// must leave every file at once. The last desk's prompt outlives it, and
// config.yaml may name another harness since, or one that can't host the
// desk, so it writes each harness's configuration folder there is, chief:
// off or not, with that harness's recipe. Where it can't (attn no longer
// runs that harness, it can't host the desk, or it refuses the recipe), it
// takes memory's part out of the prompt there instead, which the next start
// writes whole. The error says where it took memory out, and where it
// couldn't.
func (d *Desk) WriteMemory(mem string) error {
	root := d.opts.Home.ChiefConfig()
	dirs, err := os.ReadDir(root)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return fmt.Errorf("read %s: %w", root, err)
	}
	local, unread := os.ReadFile(filepath.Join(d.Home(), localPromptFile))
	if errors.Is(unread, fs.ErrNotExist) {
		unread = nil
	} else if unread != nil {
		unread = fmt.Errorf("read %s: %w", localPromptFile, unread)
	}
	system := withMemory(systemPrompt(prompt, local), mem)
	var errs []error
	for _, dir := range dirs {
		if !dir.IsDir() {
			continue
		}
		folder := filepath.Join(root, dir.Name())
		why := unread
		if why == nil {
			why = d.writeMemoryOn(dir.Name(), folder, system)
		}
		if why == nil {
			continue
		}
		took, err := dropMemory(folder)
		switch {
		case err != nil:
			errs = append(errs, fmt.Errorf("attn couldn't write the desk's prompt in %s again (%w), nor take memory out of it: %w", folder, why, err))
		case took > 0:
			errs = append(errs, fmt.Errorf("attn took memory out of the desk's prompt in %s, the next start writing it whole, since it couldn't write it again: %w", folder, why))
		}
	}
	return errors.Join(errs...)
}

// writeMemoryOn writes harness id's desk recipe in folder, with system as
// its prompt.
func (d *Desk) writeMemoryOn(id, folder, system string) error {
	h, ok := d.opts.Harness(id)
	if !ok {
		return fmt.Errorf("attn doesn't run %q here", id)
	}
	desk, ok := h.(harness.Desk)
	if !ok {
		return fmt.Errorf("%s can't host the chief", h.Name())
	}
	r, err := d.recipeOn(desk, folder, nil, system)
	if err != nil {
		return err
	}
	return d.writeConfig(folder, r.Files)
}

// dropMemory takes memory's part out of each file in folder that holds it
// as withMemory wrote it, keeping the prompt before it; a file it can't
// write again is removed. It returns how many files held it.
func dropMemory(folder string) (int, error) {
	entries, err := os.ReadDir(folder)
	if err != nil {
		return 0, fmt.Errorf("read %s: %w", folder, err)
	}
	took := 0
	var errs []error
	for _, e := range entries {
		if !e.Type().IsRegular() {
			continue
		}
		path := filepath.Join(folder, e.Name())
		b, err := os.ReadFile(path)
		if err != nil {
			errs = append(errs, fmt.Errorf("read %s: %w", path, err))
			continue
		}
		kept, _, held := bytes.CutLast(b, []byte(memoryHeading))
		if !held {
			continue
		}
		took++
		if err := writeFile(path, append(bytes.TrimRight(kept, "\n"), '\n')); err != nil {
			if gone := os.Remove(path); gone != nil {
				errs = append(errs, err, fmt.Errorf("remove %s: %w", path, gone))
			}
		}
	}
	return took, errors.Join(errs...)
}

// withMemory is system with mem after it, on a line of its own.
func withMemory(system, mem string) string {
	if mem == "" {
		return system
	}
	return strings.TrimRight(system, "\n") + "\n\n" + mem
}

// recipe returns the harness's id and desk recipe for env, with system as
// its system prompt.
func (d *Desk) recipe(env []string, system string) (string, harness.DeskRecipe, error) {
	desk, err := d.deskOf()
	if err != nil {
		return "", harness.DeskRecipe{}, err
	}
	r, err := d.recipeOn(desk, d.Config(), env, system)
	if err != nil {
		return "", harness.DeskRecipe{}, err
	}
	return d.Harness(), r, nil
}

// recipeOn is desk's recipe for env, its configuration in folder, with
// system as its system prompt.
func (d *Desk) recipeOn(desk harness.Desk, folder string, env []string, system string) (harness.DeskRecipe, error) {
	if !filepath.IsAbs(d.opts.Attn) {
		return harness.DeskRecipe{}, refuse("attn can't tell its own path, which the desk's attn mcp runs")
	}
	attnHome := "ATTN_HOME=" + d.opts.Home.Path
	r, err := desk.Desk(harness.DeskSpec{
		Home:   d.Home(),
		Config: folder,
		Prompt: system,
		MCP:    harness.Command{Argv: []string{d.opts.Attn, "mcp", "--as", "chief"}, Env: []string{attnHome}},
		Ask:    d.opts.Tools.Ask,
		Env:    append(withoutVar(env, "ATTN_HOME"), attnHome),
	})
	if nd, ok := errors.AsType[*harness.NoDesk](err); ok {
		return harness.DeskRecipe{}, &Refusal{Reason: nd.Reason}
	}
	return r, err
}

// deskOf returns the desk's harness as a desk host, or why attn won't
// start it there.
func (d *Desk) deskOf() (harness.Desk, error) {
	if d.Off() {
		return nil, refuse("config.yaml says chief: off, so attn starts no chief until you take it out")
	}
	id := d.Harness()
	h, ok := d.opts.Harness(id)
	switch {
	case !ok && d.opts.Setting().Harness == "":
		return nil, refuse("attn doesn't run %q here, the harness it starts agents on, so it starts no chief: it runs %s", id, cmp.Or(strings.Join(d.runs(), ", "), "none"))
	case !ok && isKnown(id):
		return nil, refuse("attn doesn't run %s (chief: harness: in config.yaml), so it starts no chief there: take chief: harness: out, or %s", model.HarnessWord(id), d.setTo())
	case !ok:
		return nil, refuse("attn has no harness %q (chief: harness: in config.yaml), so it starts no chief: take chief: harness: out, or %s", id, d.setTo())
	}
	desk, ok := h.(harness.Desk)
	if _, errands := h.(harness.Errands); !ok && errands {
		return nil, refuse("the chief's desk can't run on %s yet, only its errands: chief: harness: in config.yaml says where both run, so for the desk %s", h.Name(), d.setTo())
	}
	if !ok {
		return nil, refuse("%s can't host the chief: attn can't keep its rules there (no commands, no network, nothing of yours)", h.Name())
	}
	return desk, nil
}

// errandsOf returns the chief's harness as an errand runner, or why attn
// runs none: chief: off, no kind of errand on, a harness without errands,
// or one too old or not installed.
func (d *Desk) errandsOf() (harness.Errands, error) {
	switch {
	case d.Off():
		return nil, refuse("config.yaml says chief: off, so attn runs no errands")
	case d.Errands() == model.ErrandKinds{}:
		return nil, refuse(errErrandsOff)
	}
	id := d.Harness()
	h, ok := d.opts.Harness(id)
	switch {
	case !ok && model.HarnessFactsOf(id).Errands:
		return nil, refuse("attn doesn't run %s, the harness the chief runs on, so it runs no errands: harnesses: %s: enabled: true in config.yaml turns it on, at the next attn daemon restart", model.HarnessWord(id), id)
	case !ok && isKnown(id): // turned on, it would run none either
		return nil, d.noErrandsOn(model.HarnessWord(id))
	case !ok:
		return nil, refuse("attn doesn't run %q here, the harness the chief runs on, so it runs no errands", id)
	}
	e, ok := h.(harness.Errands)
	if !ok {
		return nil, d.noErrandsOn(h.Name())
	}
	err := e.CanRunErrands()
	if nd, ok := errors.AsType[*harness.NoDesk](err); ok {
		return nil, &Refusal{Reason: nd.Reason}
	}
	if err != nil {
		return nil, refuse("attn can't run %s for the chief's errands: %s", h.Name(), firstLine(err))
	}
	return e, nil
}

// noErrandsOn refuses the errands on harness name, which runs none, and says
// which that attn runs do.
func (d *Desk) noErrandsOn(name string) error {
	var ids []string
	for _, id := range d.runs() {
		if h, _ := d.opts.Harness(id); h != nil {
			if _, ok := h.(harness.Errands); ok {
				ids = append(ids, id)
			}
		}
	}
	to := "a harness that runs them, which none attn runs does"
	if len(ids) > 0 {
		to = strings.Join(ids, " or ")
	}
	return refuse("attn runs no errands of the chief's on %s: chief: harness: in config.yaml says where they run, so for errands set it to %s", name, to)
}

// prepareErrand writes an errand's prompt (name, text) and creates its
// run folder in the desk's private configuration, returning both.
func (d *Desk) prepareErrand(name, text string) (dir, promptFile string, err error) {
	dir = filepath.Join(d.Config(), errandDir)
	for _, dir := range []string{d.opts.Home.ChiefConfig(), d.Config(), dir} {
		if err := ensureDir(dir); err != nil {
			return "", "", err
		}
	}
	promptFile = filepath.Join(d.Config(), name)
	if err := writeFile(promptFile, []byte(text)); err != nil {
		return "", "", err
	}
	return dir, promptFile, nil
}

// isKnown reports whether attn knows harness id, so that where the node doesn't
// run it, config.yaml left it off as the daemon started.
func isKnown(id string) bool {
	_, ok := config.HarnessOf(id)
	return ok
}

// runs returns the harnesses attn runs (config.KnownHarnesses) that the
// node has.
func (d *Desk) runs() []string {
	var ids []string
	for _, id := range config.KnownHarnesses() {
		if _, ok := d.opts.Harness(id); ok {
			ids = append(ids, id)
		}
	}
	return ids
}

// setTo lists the harnesses chief: harness: can name: those attn runs that
// host the chief.
func (d *Desk) setTo() string {
	var ids []string
	for _, id := range d.runs() {
		if h, _ := d.opts.Harness(id); h != nil {
			if _, ok := h.(harness.Desk); ok {
				ids = append(ids, id)
			}
		}
	}
	switch len(ids) {
	case 0:
		return "set it to a harness that hosts the chief, which none attn runs does yet"
	case 1:
		return fmt.Sprintf("set it to %s, the one harness that hosts the chief yet", ids[0])
	}
	return "set it to one of the harnesses that host the chief: " + strings.Join(ids, ", ")
}

// writeHome creates the desk's private home: attn's prompt rewritten, the
// user's created empty once, and the skills and workflows folders. It
// returns the resulting system prompt: attn's, then the user's.
func (d *Desk) writeHome() (string, error) {
	dir := d.Home()
	for _, dir := range []string{dir, filepath.Join(dir, skillsDir), filepath.Join(dir, workflowsDir)} {
		if err := ensureDir(dir); err != nil {
			return "", err
		}
	}
	if err := writeFile(filepath.Join(dir, promptFile), []byte(prompt)); err != nil {
		return "", err
	}
	local := filepath.Join(dir, localPromptFile)
	f, err := os.OpenFile(local, os.O_WRONLY|os.O_CREATE|os.O_EXCL, fileMode)
	switch {
	case err == nil:
		if err := f.Close(); err != nil {
			return "", fmt.Errorf("make %s: %w", local, err)
		}
	case !errors.Is(err, fs.ErrExist):
		return "", fmt.Errorf("make %s: %w", local, err)
	}
	yours, err := os.ReadFile(local)
	if err != nil {
		return "", fmt.Errorf("read %s: %w", local, err)
	}
	return systemPrompt(prompt, yours), nil
}

// systemPrompt is attn's prompt followed by the user's, if any.
func systemPrompt(attns string, yours []byte) string {
	yours = bytes.TrimSpace(yours)
	if len(yours) == 0 {
		return attns
	}
	return strings.TrimRight(attns, "\n") + "\n\n" + string(yours) + "\n"
}

// writeConfig writes the desk's configuration files, private to the user,
// in folder, a harness's.
func (d *Desk) writeConfig(folder string, files []harness.DeskFile) error {
	for _, dir := range []string{d.opts.Home.ChiefConfig(), folder} {
		if err := ensureDir(dir); err != nil {
			return err
		}
	}
	for _, f := range files {
		if err := writeFile(filepath.Join(folder, f.Name), f.Data); err != nil {
			return err
		}
	}
	return nil
}

// ensureDir creates dir private to the user, or tightens it if it exists.
func ensureDir(dir string) error {
	if err := os.MkdirAll(dir, dirMode); err != nil {
		return fmt.Errorf("make %s: %w", dir, err)
	}
	if err := os.Chmod(dir, dirMode); err != nil {
		return fmt.Errorf("make %s yours alone: %w", dir, err)
	}
	return nil
}

// writeFile atomically replaces path with data, private to the user, so a
// desk starting meanwhile never reads half of it.
func writeFile(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	name := tmp.Name()
	_, werr := tmp.Write(data)
	if err := errors.Join(werr, tmp.Chmod(fileMode), tmp.Close()); err != nil {
		return errors.Join(fmt.Errorf("write %s: %w", path, err), os.Remove(name))
	}
	if err := os.Rename(name, path); err != nil {
		return errors.Join(fmt.Errorf("write %s: %w", path, err), os.Remove(name))
	}
	return nil
}

// withoutVar returns env without variable name.
func withoutVar(env []string, name string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		if n, _, _ := strings.Cut(kv, "="); n != name {
			out = append(out, kv)
		}
	}
	return out
}

// firstLine returns err's first line.
func firstLine(err error) string {
	line, _, _ := strings.Cut(err.Error(), "\n")
	return line
}
