package mcpserver

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/samsar/attn/internal/model"
)

// noIn is the input of a tool that takes nothing.
type noIn struct{}

type usageOut struct {
	Accounts []accountOut `json:"accounts"`
}

type accountOut struct {
	Harness   string     `json:"harness"`
	ConfigDir string     `json:"config_dir" jsonschema:"the harness's config directory, which is the account"`
	FiveHour  *windowOut `json:"five_hour,omitempty" jsonschema:"the 5-hour window; absent while attn has no number for it"`
	SevenDay  *windowOut `json:"seven_day,omitempty" jsonschema:"the 7-day window; absent while attn has no number for it"`
	AsOf      time.Time  `json:"as_of,omitzero" jsonschema:"when the harness fetched the older of the numbers"`
}

type windowOut struct {
	UsedPercent int       `json:"used_percent"`
	ResetsAt    time.Time `json:"resets_at"`
	ResetsIn    string    `json:"resets_in" jsonschema:"how long until it resets: 45s, 12m, 3h, 2d"`
}

func (t tools) usage(ctx context.Context, _ noIn) (string, usageOut, error) {
	u, err := t.r.Usage(ctx)
	if err != nil {
		return "", usageOut{}, err
	}
	out := usageOut{Accounts: []accountOut{}}
	for _, a := range u.Accounts {
		out.Accounts = append(out.Accounts, accountOut{
			Harness: clean(a.Harness), ConfigDir: clean(a.ConfigDir),
			FiveHour: t.window(a.FiveHour), SevenDay: t.window(a.SevenDay), AsOf: a.ReportedAt(),
		})
	}
	return t.usageText(out), out, nil
}

func (t tools) window(w *model.UsageWindow) *windowOut {
	if w == nil {
		return nil
	}
	return &windowOut{UsedPercent: w.Percent(), ResetsAt: w.ResetsAt, ResetsIn: model.FormatSince(w.ResetsAt.Sub(t.now()))}
}

func (t tools) usageText(u usageOut) string {
	if len(u.Accounts) == 0 {
		return "attn follows no account's usage.\n"
	}
	var s strings.Builder
	for _, a := range u.Accounts {
		fmt.Fprintf(&s, "%s, %s:\n", a.Harness, a.ConfigDir)
		for _, w := range []struct {
			name string
			w    *windowOut
		}{{"5h", a.FiveHour}, {"7d", a.SevenDay}} {
			if w.w == nil {
				fmt.Fprintf(&s, "- %s: no number yet\n", w.name)
				continue
			}
			fmt.Fprintf(&s, "- %s: %d%% used, resets in %s\n", w.name, w.w.UsedPercent, w.w.ResetsIn)
		}
		if !a.AsOf.IsZero() {
			fmt.Fprintf(&s, "as of %s ago\n", t.since(a.AsOf))
		}
	}
	return s.String()
}

type statusOut struct {
	Trust   trustOut   `json:"trust"`
	Agents  agentsOut  `json:"agents"`
	Poll    pollOut    `json:"poll" jsonschema:"attn's poll of the harness for its live sessions"`
	Hooks   hooksOut   `json:"hooks" jsonschema:"the harness's hooks, which tell attn of each change as it happens"`
	Daemon  daemonOut  `json:"daemon"`
	Harness harnessOut `json:"harness"`
}

type agentsOut struct {
	Total     int `json:"total"`
	Reporting int `json:"reporting"`
	Unknown   int `json:"unknown" jsonschema:"agents attn can't hear from"`
}

type pollOut struct {
	Every       string    `json:"every"`
	LastSuccess time.Time `json:"last_success_at,omitzero"`
	Failures    int       `json:"consecutive_failures"`
	LastError   string    `json:"last_error,omitempty"`
}

type hooksOut struct {
	Installed bool      `json:"installed"`
	LastEvent time.Time `json:"last_event_at,omitzero"`
	Events    int       `json:"events" jsonschema:"hook events heard since the daemon started"`
	Quiet     int       `json:"quiet" jsonschema:"agents whose hooks went quiet: a turn began that no hook reported"`
	Lost      int       `json:"lost" jsonschema:"hook events attn couldn't link to a session"`
}

type daemonOut struct {
	PID       int       `json:"pid"`
	Version   string    `json:"version"`
	StartedAt time.Time `json:"started_at"`
	Home      string    `json:"home"`
}

type harnessOut struct {
	Name      string `json:"name"`
	Path      string `json:"path,omitempty"`
	Version   string `json:"version,omitempty"`
	ConfigDir string `json:"config_dir"`
}

func (t tools) status(ctx context.Context, _ noIn) (string, statusOut, error) {
	st, err := t.r.Status(ctx)
	if err != nil {
		return "", statusOut{}, err
	}
	out := statusOut{
		Trust:  trustOut{Level: string(st.Trust.Level), Summary: clean(st.Trust.Summary)},
		Agents: agentsOut{Total: st.Agents.Total, Reporting: st.Agents.Reporting, Unknown: st.Agents.Unknown},
		Poll: pollOut{
			Every: (time.Duration(st.Poll.IntervalMS) * time.Millisecond).String(), LastSuccess: st.Poll.LastSuccessAt,
			Failures: st.Poll.ConsecutiveFailures, LastError: clean(st.Poll.LastError),
		},
		Hooks: hooksOut{
			Installed: st.Hooks.Installed, LastEvent: st.Hooks.LastEventAt, Events: st.Hooks.Events,
			Quiet: st.Hooks.Quiet, Lost: st.Hooks.Unmatched.Total(),
		},
		Daemon:  daemonOut{PID: st.Daemon.PID, Version: clean(st.Daemon.Version), StartedAt: st.Daemon.StartedAt, Home: clean(st.Daemon.Home)},
		Harness: harnessOut{Name: "claude", Path: clean(st.Claude.Path), Version: clean(st.Claude.Version), ConfigDir: clean(st.Claude.ConfigDir)},
	}
	return t.statusText(out), out, nil
}

func (t tools) statusText(st statusOut) string {
	var s strings.Builder
	fmt.Fprintf(&s, "attn: %s, %s\n", st.Trust.Level, st.Trust.Summary)
	fmt.Fprintf(&s, "agents: %d, %d reporting, %d unknown\n", st.Agents.Total, st.Agents.Reporting, st.Agents.Unknown)
	poll := "no success yet"
	if !st.Poll.LastSuccess.IsZero() {
		poll = "last success " + t.since(st.Poll.LastSuccess) + " ago"
	}
	fmt.Fprintf(&s, "poll: every %s, %s", st.Poll.Every, poll)
	if st.Poll.LastError != "" {
		fmt.Fprintf(&s, ", failing %d× (%s)", st.Poll.Failures, st.Poll.LastError)
	}
	s.WriteString("\n")
	hooks := "not installed"
	if st.Hooks.Installed {
		hooks = fmt.Sprintf("installed, %d events heard, %d agents quiet, %d events lost", st.Hooks.Events, st.Hooks.Quiet, st.Hooks.Lost)
	}
	fmt.Fprintf(&s, "hooks: %s\n", hooks)
	fmt.Fprintf(&s, "daemon: pid %d, version %s, up %s, home %s\n", st.Daemon.PID, st.Daemon.Version, t.since(st.Daemon.StartedAt), st.Daemon.Home)
	fmt.Fprintf(&s, "harness: %s %s at %s, config %s\n", st.Harness.Name, st.Harness.Version, st.Harness.Path, st.Harness.ConfigDir)
	return s.String()
}
