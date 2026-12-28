package cmd

import (
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/samsar/attn/internal/adapter/claude"
	"github.com/samsar/attn/internal/config"
	"github.com/samsar/attn/internal/model"
)

const (
	transcriptsTopic = "transcripts"
	// claudePeriodDays is how long Claude keeps an unused transcript by
	// default: the doctor says how to have it kept longer than that.
	claudePeriodDays = 30
	// passOverdue is how long after the last hourly look at the transcripts
	// something is wrong, since a Mac that wakes looks within a minute.
	passOverdue = 3 * time.Hour
)

// checkTranscripts says how long Claude keeps a transcript nobody uses and
// what attn keeps of those it deletes, and, on a line of its own, how to have
// Claude keep them longer. Without a daemon, or before its first look at
// them, it reads Claude's own settings.
func checkTranscripts(inst config.Install, userHome string, st model.Status, running bool, now time.Time) []finding {
	var kept model.TranscriptsStatus
	if running && st.Transcripts != nil {
		kept = *st.Transcripts
	}
	if kept.LastPassAt.IsZero() {
		r := claude.ReadRetention(inst.Home, claude.ManagedDir(), nil)
		kept.PeriodDays, kept.PeriodSet, kept.Unreadable = r.Days, r.Set, r.Unreadable
	}
	var up time.Duration
	if running {
		up = now.Sub(st.Daemon.StartedAt)
	}
	settings := filepath.Join(inst.Home, "settings.json")
	if rest, ok := strings.CutPrefix(settings, userHome+string(filepath.Separator)); ok {
		settings = filepath.Join("~", rest)
	}
	return transcriptsFindings(kept, settings, now, up)
}

// transcriptsFindings is checkTranscripts' of st at now, with settings the
// path of Claude's settings as it is written, by a daemon up for up (0 with
// none running).
func transcriptsFindings(st model.TranscriptsStatus, settings string, now time.Time, up time.Duration) []finding {
	period := "cleanupPeriodDays unset"
	if st.PeriodSet {
		period = fmt.Sprintf("cleanupPeriodDays %d", st.PeriodDays)
	}
	words := []string{fmt.Sprintf("Claude deletes a transcript unused %s (%s)", count(st.PeriodDays, "day"), period)}
	if !st.LastPassAt.IsZero() {
		words = append(words, keptWords(st))
	}
	v := pass
	if wrong := keptProblems(st, now, up); len(wrong) > 0 {
		v, words = warn, append(words, wrong...)
	} else if st.Keep == model.KeepOff {
		v = warn
	}
	out := []finding{{verdict: v, topic: transcriptsTopic, text: strings.Join(words, "; ")}}
	if !st.PeriodSet || st.PeriodDays < claudePeriodDays {
		out = append(out, finding{verdict: pass, topic: transcriptsTopic, text: `to have Claude keep every session's transcript longer, add "cleanupPeriodDays": 365 to ` + settings})
	}
	return out
}

// keptWords says what attn keeps.
func keptWords(st model.TranscriptsStatus) string {
	most := " of " + sizeWords(st.MaxBytes)
	switch {
	case st.SettingUnread && st.Copies == 0:
		return "attn has no copies"
	case st.SettingUnread:
		most = ""
	case st.Keep == model.KeepOff:
		return "attn keeps no copies (transcripts: keep: off)"
	case st.Copies == 0:
		return "attn copies them before then, none so far (up to " + sizeWords(st.MaxBytes) + ")"
	}
	whose := count(st.Agents, "agent") + "'"
	if st.Agents == 1 {
		whose += "s"
	}
	return fmt.Sprintf("attn keeps copies of %s transcripts (%s%s)", whose, sizeWords(st.Bytes), most)
}

// keptProblems says what stops attn keeping a transcript.
func keptProblems(st model.TranscriptsStatus, now time.Time, up time.Duration) []string {
	var out []string
	if st.LastPassAt.IsZero() && up > passOverdue {
		out = append(out, "attn hasn't finished a look at the transcripts since its daemon started "+model.FormatSince(up)+" ago")
	}
	if ago := now.Sub(st.LastPassAt); !st.LastPassAt.IsZero() && ago > passOverdue {
		out = append(out, "attn last looked at the transcripts "+model.FormatSince(ago)+" ago, not within the hour")
	}
	if st.SettingUnread {
		out = append(out, "config.yaml's transcripts: hasn't been read since the daemon started, so attn makes no copies and drops none for room (attn keys check says what to fix)")
	}
	if st.Dropped > 0 {
		out = append(out, fmt.Sprintf("it dropped %s since %s to stay within transcripts: max:",
			copies(st.Dropped), st.DroppedSince.In(time.Local).Format("Jan 2")))
	}
	if st.NoRoom > 0 {
		out = append(out, "transcripts: max: has no room for a copy of "+count(st.NoRoom, "more transcript"))
	}
	if st.LowSpace {
		out = append(out, "the disk has too little space free to copy more")
	}
	if st.Lost > 0 {
		out = append(out, copies(st.Lost)+" had gone from attn's home when the daemon started")
	}
	if st.Unrecorded > 0 {
		out = append(out, "attn.db had no record of "+copies(st.Unrecorded)+", which the daemon removed as it started")
	}
	if st.LastError != "" {
		whose := ""
		if st.ErrorAgent != "" {
			whose = " (" + st.ErrorAgent + ")"
		}
		out = append(out, "attn "+st.LastError+whose)
	}
	if len(st.Unreadable) > 0 {
		out = append(out, "can't read "+strings.Join(st.Unreadable, ", ")+", so attn goes by the settings it can read")
	}
	return out
}

func copies(n int) string {
	if n == 1 {
		return "1 copy"
	}
	return fmt.Sprintf("%d copies", n)
}

// sizeWords writes a size, one that is a whole number of binary units in
// them, as config.yaml may give it.
func sizeWords(n int64) string {
	switch {
	case n > 0 && n%(1<<30) == 0:
		return fmt.Sprintf("%d GiB", n>>30)
	case n > 0 && n%(1<<20) == 0:
		return fmt.Sprintf("%d MiB", n>>20)
	}
	return model.FormatBytes(uint64(max(n, 0)))
}
