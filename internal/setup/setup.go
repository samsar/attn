// Package setup keeps what you answered attn's setup, and what the board
// remembers for the next one: setup.json in attn's home, which attn setup and
// the board write.
package setup

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"time"

	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/safefile"
)

// Answers is what you answered. The zero value is a setup you never answered.
type Answers struct {
	// At is when setup last ran or you put it off, Later that you put it off.
	At    time.Time `json:"at,omitzero"`
	Later bool      `json:"later,omitempty"`
	// Offered are the harnesses setup has shown you, by id: one found since is
	// offered on the board's status line.
	Offered []string `json:"offered,omitempty"`
	// Hooks are the hooks attn put in each harness, by its id: the events they
	// run on, or none for a plugin.
	Hooks map[string][]string `json:"hooks,omitempty"`
	// MCP are the harnesses setup gave attn's tools, by id.
	MCP []string `json:"mcp,omitempty"`
	// Linger: setup turned systemd's lingering on for you.
	Linger bool `json:"linger,omitempty"`
	// Daily has attn ask GitHub once a day whether there is a newer version.
	Daily bool `json:"daily,omitempty"`
	// Newest is the newest attn GitHub knew of, and LookedAt when it was asked.
	Newest   string    `json:"newest,omitempty"`
	LookedAt time.Time `json:"looked_at,omitzero"`
	// Seen is the released version a board last opened as: a newer one says what
	// is new.
	Seen string `json:"seen,omitempty"`
	// Notes are what the next board tells you, once.
	Notes []string `json:"notes,omitempty"`
	// Started is where a board last started an agent.
	Started Started `json:"started,omitzero"`
}

// Started is the host an agent started on and its harness, by id: this Mac, and
// the default harness, where "".
type Started struct {
	Host    string `json:"host,omitempty"`
	Harness string `json:"harness,omitempty"`
}

// Answered reports whether you answered setup, if only to put it off.
func (a Answers) Answered() bool { return !a.At.IsZero() }

// Offer notes that setup showed you harnesses ids.
func (a *Answers) Offer(ids ...string) {
	for _, id := range ids {
		if !slices.Contains(a.Offered, id) {
			a.Offered = append(a.Offered, id)
		}
	}
}

// PutHooks notes that attn's hooks went in harness id, on events.
func (a *Answers) PutHooks(id string, events []string) {
	if a.Hooks == nil {
		a.Hooks = map[string][]string{}
	}
	a.Hooks[id] = events
}

// Tell has the next board tell you note, once.
func (a *Answers) Tell(note string) {
	if !slices.Contains(a.Notes, note) {
		a.Notes = append(a.Notes, note)
	}
}

// Read is what you answered in h; none where the file is missing.
func Read(h home.Home) (Answers, error) {
	b, err := os.ReadFile(h.Setup())
	if errors.Is(err, fs.ErrNotExist) {
		return Answers{}, nil
	}
	if err != nil {
		return Answers{}, fmt.Errorf("read setup's answers: %w", err)
	}
	return parse(b)
}

func parse(b []byte) (Answers, error) {
	var a Answers
	if len(b) == 0 {
		return a, nil
	}
	if err := json.Unmarshal(b, &a); err != nil {
		return Answers{}, fmt.Errorf("read setup's answers: %w", err)
	}
	return a, nil
}

// Change changes what is kept in h, an attn home. A file that can't be read is
// begun anew.
func Change(h home.Home, change func(*Answers)) error {
	_, err := safefile.Edit(h.Setup(), 0o600, func(f safefile.File) ([]byte, error) {
		a, err := parse(f.Data)
		if err != nil {
			a = Answers{}
		}
		change(&a)
		b, err := json.MarshalIndent(a, "", "  ")
		if err != nil {
			return nil, err
		}
		return append(b, '\n'), nil
	}, nil)
	if err != nil {
		return fmt.Errorf("keep setup's answers: %w", err)
	}
	return nil
}
