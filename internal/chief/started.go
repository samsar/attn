package chief

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
)

// The desk keeps itself current: each start writes started.json in its
// configuration folder, beside the files it started with, recording the
// attn build, the run, when, its recipe (Fingerprint), the relay version
// its attn mcp speaks and the tools its settings ask the person about. The
// daemon reloads the desk when its attn mcp relays a version the daemon
// doesn't serve (a desk an older attn started), or when the recipe it would
// write now differs: a relay takes a new build's tools with no reload. The
// current recipe is computed in memory without writing anything, and its
// one on-disk input (prompt.local.md) is reread only when its size or
// modification time changes.

// startedFile records the desk's start, in its configuration folder.
const startedFile = "started.json"

// Fingerprint hashes a recipe: its system prompt (attn's and the user's),
// and the rest (arguments, every file it writes, the prompt's included, and
// the instructions its attn mcp's client reads once, as it starts), so that
// a change elsewhere changes only Recipe.
type Fingerprint struct {
	Prompt string `json:"prompt"`
	Recipe string `json:"recipe"`
}

// Started is a desk start as started.json records it: the attn build, the
// run id, when, the recipe's fingerprint, the relay version its attn mcp
// speaks (0 for a start by an attn before the relay), and the tools its
// settings have the harness ask the person about before each call.
type Started struct {
	Build model.Build `json:"build"`
	Run   string      `json:"run"`
	At    time.Time   `json:"started_at"`
	Fingerprint
	Relay int      `json:"relay"`
	Ask   []string `json:"ask"`
}

// ErrNoStart means started.json is missing, unreadable or malformed, so
// it says nothing about the build that started the desk.
var ErrNoStart = errors.New("no start of the desk on record")

// fingerprintOf returns r's fingerprint with system as its system prompt
// and told as its attn mcp's instructions. Its environment, which depends
// on who asked, isn't part of it.
func fingerprintOf(r harness.DeskRecipe, system, told string) Fingerprint {
	prompt := sha256.Sum256([]byte(system))
	h := sha256.New()
	h.Write(fmt.Appendf(nil, "%d\x00%s", len(told), told))
	for _, a := range r.Args {
		h.Write([]byte(a))
		h.Write([]byte{0})
	}
	for _, f := range r.Files {
		h.Write(fmt.Appendf(nil, "%s\x00%d\x00", f.Name, len(f.Data)))
		h.Write(f.Data)
	}
	return Fingerprint{Prompt: hex.EncodeToString(prompt[:]), Recipe: hex.EncodeToString(h.Sum(nil))}
}

// localStat is how a change to prompt.local.md is detected: its size and
// modification time, or that it is missing.
type localStat struct {
	size    int64
	mod     time.Time
	missing bool
}

// fingerprintKey is what the current recipe depends on besides attn's
// build: the desk's harness, and prompt.local.md as it stands.
type fingerprintKey struct {
	harness string
	local   localStat
}

// Fingerprint returns the recipe's fingerprint as attn would start the
// desk now, writing nothing. It is recomputed only when the desk's harness
// or prompt.local.md (by size and modification time) changed since the
// last call. It returns a *Refusal when attn wouldn't start the desk.
func (d *Desk) Fingerprint() (Fingerprint, error) {
	key := fingerprintKey{harness: d.Harness()}
	local := filepath.Join(d.Home(), localPromptFile)
	switch info, err := os.Stat(local); {
	case errors.Is(err, fs.ErrNotExist):
		key.local.missing = true
	case err != nil:
		return Fingerprint{}, fmt.Errorf("look at %s: %w", local, err)
	default:
		key.local = localStat{size: info.Size(), mod: info.ModTime()}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.fingerprinted && d.fingerprintKey == key {
		return d.fingerprint, nil
	}
	var yours []byte
	if !key.local.missing {
		b, err := os.ReadFile(local)
		if err != nil {
			return Fingerprint{}, fmt.Errorf("read %s: %w", local, err)
		}
		yours = b
	}
	system := systemPrompt(prompt, yours)
	_, r, err := d.recipe(nil, system)
	if err != nil {
		return Fingerprint{}, err
	}
	d.fingerprint, d.fingerprintKey, d.fingerprinted = fingerprintOf(r, system, d.opts.Tools.Instructions), key, true
	return d.fingerprint, nil
}

// LastStarted returns the desk's last start: as this daemon wrote it, else
// as started.json says, read once and cached until the next start. It
// returns ErrNoStart when the file is missing, unreadable or malformed.
func (d *Desk) LastStarted() (Started, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.startedRead {
		d.started, d.startedErr = readStarted(filepath.Join(d.Config(), startedFile))
		d.startedRead = true
	}
	return d.started, d.startedErr
}

// StartRecord is the desk's recorded last start, or none and why. A
// reload records its start before ending the desk's Claude, whose
// replacement reads the files it describes, and puts this record back
// (Restore) if the new Claude didn't start.
type StartRecord struct {
	start Started
	err   error
}

// StartRecord returns the desk's current start record (LastStarted).
func (d *Desk) StartRecord() StartRecord {
	s, err := d.LastStarted()
	return StartRecord{start: s, err: err}
}

// Restore makes rec the desk's last start again, rewriting started.json,
// or removing it when rec had none, so a reload that failed to start the
// new Claude never leaves it claiming the desk runs what it doesn't.
func (d *Desk) Restore(rec StartRecord) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if rec.err == nil {
		return d.writeStarted(rec.start)
	}
	path := filepath.Join(d.Config(), startedFile)
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("put the desk's start back: %w", err)
	}
	d.started, d.startedErr, d.startedRead = Started{}, rec.err, true
	return nil
}

// readStarted reads started.json at path, strictly.
func readStarted(path string) (Started, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return Started{}, fmt.Errorf("%w: %w", ErrNoStart, err)
	}
	var s Started
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&s); err != nil {
		return Started{}, fmt.Errorf("%w: %w", ErrNoStart, err)
	}
	if s.Run == "" || s.Build.Version == "" || s.Prompt == "" || s.Recipe == "" || s.At.IsZero() {
		return Started{}, fmt.Errorf("%w: it names no run, build, recipe or time", ErrNoStart)
	}
	return s, nil
}

// writeStarted atomically writes s as started.json, private to the user,
// and caches it as the desk's last start. Callers hold mu.
func (d *Desk) writeStarted(s Started) error {
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return fmt.Errorf("write the desk's start: %w", err)
	}
	if err := writeFile(filepath.Join(d.Config(), startedFile), append(b, '\n')); err != nil {
		return err
	}
	d.started, d.startedErr, d.startedRead = s, nil, true
	return nil
}
