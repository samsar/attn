package state

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
)

// Status reports whether attn can trust what it shows at now, per harness. The
// top-level Claude fields are kept for one release. Unreadable parts of attn.db
// are left out and logged at debug: the status is the diagnosis, so it must
// answer whatever else fails.
func (s *State) Status(now time.Time) model.Status {
	info, err := s.store.Info()
	if err != nil {
		s.log.Debug("read attn.db on disk", "err", err)
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	h := s.healthOf(HarnessClaude)
	total, unknown, _ := s.reporting()
	poll := s.pollOf(h, now)
	poll.SkippedEntries += len(s.strays)
	return model.Status{
		Trust:  s.trust,
		Agents: model.AgentCounts{Total: total, Reporting: total - unknown, Unknown: unknown},
		Poll:   poll,
		Store: model.StoreInfo{
			SizeBytes: info.SizeBytes, LastBackupAt: info.LastBackup, BackupError: firstLine(info.BackupError),
			WriteError: s.storeErr, FailingSince: s.storeFailingSince,
		},
		Hooks:     h.Hooks,
		Usage:     h.Usage,
		Daemon:    s.opts.Daemon,
		Claude:    model.ClaudeInfo{Path: h.Path, Version: h.Version, ConfigDir: s.opts.ClaudeConfigDir},
		Harnesses: s.harnesses(now),
	}
}

// NoteUpgrade notes why the build now at the daemon's path doesn't take its
// place, "" for nothing in the way.
func (s *State) NoteUpgrade(why string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.opts.Daemon.UpgradeRefused = why
}

// pollOf reports how the node's observations of a harness are going, as h
// says, at now. Callers hold mu.
func (s *State) pollOf(h node.HarnessHealth, now time.Time) model.Poll {
	poll := model.Poll{
		IntervalMS:          s.health.Interval.Milliseconds(),
		LastAttemptAt:       h.LastAttempt,
		LastSuccessAt:       h.LastSuccess,
		DurationMS:          h.LastDuration.Milliseconds(),
		ConsecutiveFailures: h.ConsecutiveFailures,
		LastError:           h.LastError,
		SkippedEntries:      h.Skipped,
		IgnoredEntries:      h.Ignored,
	}
	if !h.LastSuccess.IsZero() {
		age := now.Sub(h.LastSuccess).Milliseconds()
		poll.AgeMS = &age
	}
	return poll
}

// harnesses describes each harness the node runs, in order: identity,
// capabilities, default, executable, version, and how its observations, its
// hooks and its usage numbers are going. Callers hold mu.
func (s *State) harnesses(now time.Time) []model.HarnessStatus {
	out := make([]model.HarnessStatus, 0, len(s.opts.Harnesses))
	byDefault := s.defaultHarness()
	for _, info := range s.opts.Harnesses {
		h := s.healthOf(info.ID)
		hs := model.HarnessStatus{
			ID: info.ID, Name: info.Name, Default: info.ID == byDefault, Path: h.Path, Missing: h.Missing(), Version: h.Version, ServerVersion: h.ServerVersion,
			Capabilities: append([]string{}, info.Capabilities...),
			Poll:         s.pollOf(h, now),
			Hooks:        h.Hooks,
		}
		// Claude's is the status's own.
		if info.ID != HarnessClaude && slices.Contains(info.Capabilities, model.CapUsage) {
			hs.Usage = &h.Usage
		}
		out = append(out, hs)
	}
	return out
}

// DefaultHarness is the harness a run starts on when none is asked for.
func (s *State) DefaultHarness() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.defaultHarness()
}

// defaultHarness is DefaultHarness. Callers hold mu.
func (s *State) defaultHarness() string {
	if s.opts.DefaultHarness != "" {
		return s.opts.DefaultHarness
	}
	return model.DefaultHarnessOf(harnessIDs(s.opts.Harnesses), func(id string) bool { return s.found[id] || !s.healthOf(id).Missing() })
}

// noteFound notes the harnesses installed now: one that goes missing, as while it
// updates itself, stays the default, so that no prompt meant for it goes to
// another provider's. Callers hold mu.
func (s *State) noteFound() {
	for h := range s.harnessHealths() {
		if h.Path != "" {
			s.found[h.Harness] = true
		}
	}
}

// noneInstalled reports whether none of the harnesses the node runs is
// installed. Callers hold mu.
func (s *State) noneInstalled() bool {
	listed := false
	for h := range s.harnessHealths() {
		listed = true
		if !h.Missing() {
			return false
		}
	}
	return listed
}

// judgeTrust judges the state's view, without Since: the node judges each
// harness, and the state adds whether writes work and what the agents say. A
// harness that is only waiting to be seen, as the daemon has just started, is
// no problem: the summary says so after what stands, its agents, unknown
// until then, left out of that. Summaries name clock times so the text
// doesn't change every second. Callers hold mu.
func (s *State) judgeTrust() model.Trust {
	if why := s.quiet(); why != "" {
		return degraded(why)
	}
	if s.storeErr != "" {
		return degraded(fmt.Sprintf("can't save to attn.db since %s: %s", clock(s.storeFailingSince), s.storeErr))
	}

	total, unknown, awaited, reason := s.reportingCounts()
	warming := s.warmingWords()
	switch total, unknown = total-awaited, unknown-awaited; {
	case unknown > 0:
		return degraded(fmt.Sprintf("%d of %d agents unknown: %s", unknown, total+awaited, reason))
	case warming != "" && total == 0:
		return ok(warming)
	case warming != "" && total == 1:
		return ok("1 agent reporting; " + warming)
	case warming != "":
		return ok(fmt.Sprintf("%d agents reporting; %s", total, warming))
	case total == 0 && s.noneInstalled():
		return ok(model.NoneInstalledWords(harnessIDs(s.opts.Harnesses)))
	case total == 0:
		return ok("no agents running")
	case total == 1:
		return ok("1 agent reporting")
	}
	return ok(fmt.Sprintf("all %d agents reporting", total))
}

// reporting counts the board's agents whose runs are live and, of those, the
// ones whose activity is unknown, with the reason of the longest unknown but
// for those of a harness still waiting to be seen. Callers hold mu.
func (s *State) reporting() (total, unknown int, reason string) {
	total, unknown, _, reason = s.reportingCounts()
	return total, unknown, reason
}

// reportingCounts computes total live on-board agents, unknown count, awaited
// count (unknown solely because their local harness is warming), and the
// reason of the longest-unknown non-awaited agent in a single pass without
// building full agent views or sorting. Callers hold mu.
func (s *State) reportingCounts() (total, unknown, awaited int, reason string) {
	var (
		longest   time.Time
		longestID string
	)
	for id, a := range s.agents {
		if s.isChief(id) || a.activity == model.ActivityEnded {
			continue
		}
		st := model.StateOf(a.rec.Intent.Kind, a.activity)
		if !st.OnBoard() {
			continue
		}
		if a.startedBy != "" && s.underParent(s.view(a)) {
			continue
		}
		total++
		if a.activity != model.ActivityUnknown {
			continue
		}
		unknown++
		if a.rec.Host == s.opts.NodeID && s.healthOf(a.rec.Harness).Warming {
			awaited++
			continue
		}
		since := a.since
		if a.rec.Intent.Kind != model.IntentActive {
			since = a.rec.Intent.At
		}
		if reason == "" || since.Before(longest) || (since.Equal(longest) && id < longestID) {
			reason, longest, longestID = strings.TrimPrefix(a.detail, "unknown: "), since, id
		}
	}
	return total, unknown, awaited, reason
}

// warmingWords says which harness is waiting to be seen, as the daemon has
// just started, and what it waits for, "" for none. Callers hold mu.
func (s *State) warmingWords() string {
	for h := range s.harnessHealths() {
		if h.Warming {
			return notSeenYet(h)
		}
	}
	return ""
}

func notSeenYet(h node.HarnessHealth) string {
	return h.Harness + " agents not seen yet: " + h.LastError
}

// quiet says why the node's view of the first such harness doesn't stand
// (observations failing, too old, or none yet, with the harness's reason), or
// "" while every one stands, or is only waiting for its first (warming).
// Callers hold mu.
func (s *State) quiet() string {
	listed := false
	for h := range s.harnessHealths() {
		listed = true
		switch {
		case !h.LastSuccess.IsZero() && !h.Stale, h.Warming:
		case h.ConsecutiveFailures > 0:
			return fmt.Sprintf("%s agents failing since %s: %s", h.Harness, clock(h.FailingSince), h.LastError)
		case h.LastSuccess.IsZero() && h.LastError != "":
			return notSeenYet(h)
		case h.LastSuccess.IsZero():
			return "no poll result since " + clock(s.opts.Start)
		default:
			return "no poll result since " + clock(h.LastSuccess)
		}
	}
	if !listed {
		return "no poll result since " + clock(s.opts.Start)
	}
	return ""
}

func ok(summary string) model.Trust {
	return model.Trust{Level: model.TrustOK, Summary: summary}
}

func degraded(summary string) model.Trust {
	return model.Trust{Level: model.TrustDegraded, Summary: summary}
}

func clock(t time.Time) string {
	return t.Local().Format(time.TimeOnly)
}
