package mcpserver

import (
	"cmp"
	"context"
	"fmt"
	"math"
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
	Host      string     `json:"host,omitempty" jsonschema:"the host the account is on; absent for this machine"`
	Limits    []limitOut `json:"limits" jsonschema:"the account's limits, the main one first"`
	FiveHour  *windowOut `json:"five_hour,omitempty" jsonschema:"the first limit's 5-hour window; absent while attn has no number for it"`
	SevenDay  *windowOut `json:"seven_day,omitempty" jsonschema:"the first limit's 7-day window; absent while attn has no number for it"`
	AsOf      time.Time  `json:"as_of,omitzero" jsonschema:"when the harness fetched the first limit's numbers"`
}

type limitOut struct {
	ID         string           `json:"id"`
	Name       string           `json:"name,omitempty" jsonschema:"the harness's name for the limit; absent where it gives none"`
	ReportedAt time.Time        `json:"reported_at,omitzero" jsonschema:"when the harness fetched the numbers"`
	Windows    []limitWindowOut `json:"windows" jsonschema:"the shortest first, one of unknown length last"`
}

type limitWindowOut struct {
	Slot        string    `json:"slot" jsonschema:"the harness's own name for the window within its limit: an id, not its length"`
	Minutes     int       `json:"minutes,omitempty" jsonschema:"how long the window is, in minutes; absent where the harness doesn't say"`
	UsedPercent *int      `json:"used_percent,omitempty" jsonschema:"can pass 100; absent while attn has no number for it"`
	ResetsAt    time.Time `json:"resets_at,omitzero" jsonschema:"absent where the harness doesn't say, or once it has"`
	ResetsIn    string    `json:"resets_in,omitempty" jsonschema:"how long until it resets: 45s, 12m, 3h, 2d"`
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
		acc := accountOut{
			Harness: clean(a.Harness), ConfigDir: clean(a.ConfigDir), Host: clean(a.Host), Limits: t.limits(a.Limits),
			FiveHour: t.window(a.FiveHour), SevenDay: t.window(a.SevenDay),
		}
		if len(a.Limits) > 0 {
			acc.AsOf = a.Limits[0].AsOf()
		}
		out.Accounts = append(out.Accounts, acc)
	}
	return t.usageText(out), out, nil
}

func (t tools) limits(limits []model.UsageLimit) []limitOut {
	out := make([]limitOut, len(limits))
	for i, l := range limits {
		out[i] = limitOut{ID: clean(l.ID), Name: clean(l.Name), ReportedAt: l.AsOf(), Windows: make([]limitWindowOut, len(l.Windows))}
		for j, w := range l.Windows {
			win := limitWindowOut{Slot: clean(w.Slot), Minutes: w.Minutes}
			if pct, ok := w.Percent(); ok {
				win.UsedPercent = &pct
				if !w.ResetsAt.IsZero() {
					win.ResetsAt, win.ResetsIn = w.ResetsAt, model.FormatSince(w.ResetsAt.Sub(t.now()))
				}
			}
			out[i].Windows[j] = win
		}
	}
	return out
}

func (t tools) window(w *model.UsageWindow) *windowOut {
	if w == nil {
		return nil
	}
	return &windowOut{UsedPercent: int(math.Round(w.UsedPercent)), ResetsAt: w.ResetsAt, ResetsIn: model.FormatSince(w.ResetsAt.Sub(t.now()))}
}

func (t tools) usageText(u usageOut) string {
	if len(u.Accounts) == 0 {
		return "attn follows no account's usage.\n"
	}
	var s strings.Builder
	for _, a := range u.Accounts {
		who := a.Harness
		if a.Host != "" {
			who += " on " + a.Host
		}
		fmt.Fprintf(&s, "%s, %s:\n", who, a.ConfigDir)
		if len(a.Limits) == 0 {
			s.WriteString(t.limitText(limitOut{}))
		}
		for _, l := range a.Limits {
			if len(a.Limits) > 1 {
				fmt.Fprintf(&s, "%s:\n", cmp.Or(l.Name, l.ID))
			}
			s.WriteString(t.limitText(l))
		}
	}
	return s.String()
}

// limitText is a line for each of l's windows, called by its length, or one
// for a limit of none, then how old the numbers are.
func (t tools) limitText(l limitOut) string {
	windows := l.Windows
	if len(windows) == 0 {
		windows = []limitWindowOut{{}}
	}
	var s strings.Builder
	for _, w := range windows {
		fmt.Fprintf(&s, "- %s: ", model.WindowLabel(w.Minutes))
		switch {
		case w.UsedPercent == nil:
			s.WriteString("no number yet\n")
		case w.ResetsIn == "":
			fmt.Fprintf(&s, "%d%% used\n", *w.UsedPercent)
		default:
			fmt.Fprintf(&s, "%d%% used, resets in %s\n", *w.UsedPercent, w.ResetsIn)
		}
	}
	if !l.ReportedAt.IsZero() {
		fmt.Fprintf(&s, "as of %s ago\n", t.since(l.ReportedAt))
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
