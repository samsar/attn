package cmd

import (
	"context"
	"log/slog"
	"os"
	"slices"

	"github.com/spf13/cobra"

	"github.com/samsar/attn/internal/adapter"
	"github.com/samsar/attn/internal/adapter/codex"
	"github.com/samsar/attn/internal/daemon"
	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/hookfile"
	"github.com/samsar/attn/internal/setup"
)

// newDaemonCheckCmd is what a running daemon asks the build that took its
// file's place, before it lets it take its own.
func newDaemonCheckCmd() *cobra.Command {
	var schema int64
	cmd := &cobra.Command{
		Use:    "check",
		Short:  "Say whether this attn can serve this home (run by the daemon)",
		Hidden: true,
		Args:   cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			h, err := home.Resolve()
			if err != nil {
				return err
			}
			if err := h.Check(); err != nil {
				return err
			}
			if _, err := daemonOptions(h, slog.New(slog.DiscardHandler)); err != nil {
				return err
			}
			return daemon.Check(schema)
		},
	}
	cmd.Flags().Int64Var(&schema, "schema", 0, "attn.db's schema")
	return cmd
}

// renewHooks brings attn's hooks up to this build's, once, as its daemon
// starts.
func (d deps) renewHooks(_ context.Context, log *slog.Logger) {
	b := boardSetup{d}
	s, err := b.settingUp()
	if err != nil {
		log.Warn("attn's hooks weren't looked at", "err", err)
		return
	}
	s.renewHooks(log)
}

// renewHooks brings attn's hooks up to this build's where this home's setup put
// them in, and they are in still: an event new in this build gets its hook, a
// plugin its files, and an event whose hook you took out stays without. Where
// this attn's own home has hooks setup keeps no record of, as an attn before
// setup.json left them, it begins one with what is there.
func (s settingUp) renewHooks(log *slog.Logger) {
	if s.attnErr != nil || s.unread != "" {
		return
	}
	a, err := setup.Read(s.h)
	if err != nil {
		log.Warn("attn's hooks weren't looked at", "err", err)
		return
	}
	def, err := home.Default()
	own := err == nil && def.Path == s.h.Path
	for _, id := range s.found() {
		k, _ := adapter.Kinds.Get(id)
		site := s.site(k)
		put, recorded := a.Hooks[id]
		events := hookEvents(id)
		if len(events) > 0 {
			site.Attn = sameAttn(site)
		}
		if !recorded && !own {
			continue
		}
		if !k.Hooks.Stand(site).In {
			if recorded {
				log.Info("attn's hooks weren't brought up to date: none there runs this attn", "harness", id, "attn", site.Attn)
			}
			continue
		}
		if !recorded {
			put = events
		}
		if len(events) > 0 {
			in, err := eventsIn(site)
			if err != nil {
				log.Warn("attn's hooks weren't looked at", "harness", id, "err", err)
				continue
			}
			site.Without = without(put, in)
		}
		edit, err := k.Hooks.Put(site)
		if err != nil {
			log.Warn("attn's hooks weren't brought up to date", "harness", id, "err", err)
			continue
		}
		if recorded && !edit.Changed && slices.Equal(put, events) {
			continue
		}
		if edit.Changed {
			log.Info("brought attn's hooks up to date", "harness", id, "in", site.In, "left_out", site.Without)
		}
		err = setup.Change(s.h, func(a *setup.Answers) {
			a.PutHooks(id, events)
			if edit.Changed && id == codex.ID {
				a.Tell("attn's hooks in Codex changed with this version: " + codex.Trust + " again")
			}
		})
		if err != nil {
			log.Warn("attn's hooks weren't noted", "harness", id, "err", err)
		}
	}
}

// eventsIn are the events that run a hook of attn's, at whatever path, in site's
// file.
func eventsIn(site harness.Site) ([]string, error) {
	doc, err := os.ReadFile(site.In)
	if err != nil {
		return nil, err
	}
	return hookfile.Events(doc, func(command string) bool {
		_, ok := hookfile.EventOf(command)
		return ok
	})
}

// sameAttn is the path by which the hooks in site's file run site's attn: a
// daemon's PATH may find the same file by another link than your shell's, and
// your hooks keep theirs.
func sameAttn(site harness.Site) string {
	doc, err := os.ReadFile(site.In)
	if err != nil {
		return site.Attn
	}
	path := site.Attn
	_, _ = hookfile.Events(doc, func(command string) bool {
		if at := hookfile.AttnOf(command); at != "" && sameFile(at, site.Attn) {
			path = at
		}
		return false
	})
	return path
}

func sameFile(a, b string) bool {
	ai, err := os.Stat(a)
	if err != nil {
		return false
	}
	bi, err := os.Stat(b)
	return err == nil && os.SameFile(ai, bi)
}
