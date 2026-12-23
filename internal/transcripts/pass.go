package transcripts

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/state"
	"github.com/samsar/attn/internal/store"
)

// pass is one look at every conversation's transcript.
type pass struct {
	k   *Keeper
	ctx context.Context
	now time.Time
	set model.TranscriptsSetting
	// setRead says set was read; until it is, no copy is made, or deleted by
	// it.
	setRead bool
	// period is how long Claude keeps an unused transcript, and lead how long
	// before that ends attn copies it.
	period, lead time.Duration
	// convs are the conversations by session id, and rows the copies' rows.
	convs map[string]state.LocalConversation
	rows  map[string]store.KeptTranscript
	notes map[string]state.TranscriptNote
	// failed holds the sessions whose copy failed in this pass.
	failed map[string]bool

	read, copiedBytes                          int64
	copied, dropped, capped, stale, back, wait int
	noRoom                                     int
	lowSpace                                   bool
}

// tooBig is a transcript whose copy didn't fit in room.
type tooBig struct {
	size int64
	at   time.Time
	room int64
}

// looked is a conversation with its transcript as a pass finds it.
type looked struct {
	state.LocalConversation
	file harness.TranscriptFile
}

// Pass looks at every conversation's transcript once: it copies those Claude
// will soon delete, forgets the copies no longer needed, keeps the copies
// within their size, and says which transcripts are gone or going without
// one.
func (k *Keeper) Pass(ctx context.Context) {
	set, read := k.o.Setting()
	p := &pass{k: k, ctx: ctx, now: k.o.Now(), set: set, setRead: read, notes: map[string]state.TranscriptNote{}, failed: map[string]bool{}}
	if err := p.run(); err != nil {
		if ctx.Err() != nil {
			return
		}
		p.fail("", "", "couldn't look at the transcripts", err)
		return
	}
	k.o.Note(p.notes)
	k.recovered(p.failed)
	p.report()
}

func (p *pass) run() error {
	convs, err := p.k.o.Conversations()
	if err != nil {
		return err
	}
	rows, err := p.k.o.Store.Kept(p.ctx)
	if err != nil {
		return err
	}
	p.convs, p.rows = map[string]state.LocalConversation{}, map[string]store.KeptTranscript{}
	var folders []string
	for _, c := range convs {
		if c.Harness != p.k.o.Harness || !sessionIDShape.MatchString(c.SessionID) {
			continue
		}
		p.convs[c.SessionID] = c
		if c.OnBoard {
			folders = append(folders, c.Cwd)
		}
	}
	for _, row := range rows {
		p.rows[row.SessionID] = row
	}
	retention := p.k.o.Files.Retention(folders)
	p.k.statusMu.Lock()
	p.k.retention = retention
	p.k.statusMu.Unlock()
	p.period = days(retention.Days)
	p.lead = min(maxLead, p.period/2)

	p.dropUnwanted()
	var due []looked
	for _, c := range p.candidates() {
		if p.ctx.Err() != nil {
			return p.ctx.Err()
		}
		if l, ok := p.look(c); ok {
			due = append(due, l)
		}
	}
	// The most valuable first: what is less so is copied into the room left.
	slices.SortFunc(due, func(a, b looked) int {
		return compare(a.LocalConversation, a.file.ModTime, b.LocalConversation, b.file.ModTime)
	})
	for _, l := range due {
		if p.ctx.Err() != nil {
			return p.ctx.Err()
		}
		p.copy(l)
	}
	p.fit()
	return p.ctx.Err()
}

// wants reports whether the setting has attn copy c's transcript: none while
// it isn't read.
func (p *pass) wants(c state.LocalConversation) bool {
	if !p.setRead {
		return false
	}
	switch p.set.Keeps() {
	case model.KeepAll:
		return true
	case model.KeepBoard:
		return c.OnBoard
	case model.KeepOff:
	}
	return false
}

// dropUnwanted removes what a restore cut short left beside a transcript,
// which nothing finds once its copy's row is gone, then drops the copies the
// setting doesn't keep, or of conversations attn no longer has.
func (p *pass) dropUnwanted() {
	for session, row := range p.rows {
		p.k.restoreMu.Lock()
		err := p.k.o.Files.DropLeftover(row.Dir, session)
		p.k.restoreMu.Unlock()
		if err != nil {
			p.fail(session, row.AgentID, "couldn't remove what a restore left", err)
		}
		c, known := p.convs[session]
		if (!known || (p.setRead && !p.wants(c))) && p.drop(row) {
			p.dropped++
		}
	}
}

// candidates returns the conversations to look at: those attn keeps, and
// those whose card may have something to say.
func (p *pass) candidates() []state.LocalConversation {
	var out []state.LocalConversation
	for _, c := range p.convs {
		if p.wants(c) || (c.OnBoard && c.Current) {
			out = append(out, c)
		}
	}
	return out
}

// look compares c's transcript with attn's copy: it forgets a copy whose
// transcript is in use again, and reports a transcript that needs a copy. It
// notes what c's card says where attn has none and won't make one.
func (p *pass) look(c state.LocalConversation) (looked, bool) {
	l := looked{LocalConversation: c}
	file, err := p.k.o.Files.TranscriptFile(c.Cwd, c.SessionID)
	if err != nil {
		p.fail(c.SessionID, c.AgentID, "couldn't look for a transcript", err)
		return l, false
	}
	l.file = file
	row, kept := p.rows[c.SessionID]
	if file.Path == "" {
		switch {
		case kept:
			p.record(row, true)
		case c.Begun:
			p.gone(c)
		}
		return l, false
	}
	due := !file.ModTime.After(p.now.Add(p.lead - p.period))
	switch {
	case kept && copyOf(row, file):
		p.record(row, false)
		return l, false
	case kept && !due:
		if p.drop(row) {
			if row.RestoredAt.IsZero() {
				p.stale++
			} else {
				p.back++
			}
		}
		return l, false
	case due && !p.wants(c):
		p.going(c, file.ModTime)
		return l, false
	}
	return l, due
}

// record keeps in row whether Claude has deleted its transcript.
func (p *pass) record(row store.KeptTranscript, gone bool) {
	if gone != row.GoneAt.IsZero() {
		return
	}
	k := p.k
	k.mu.Lock()
	defer k.mu.Unlock()
	// Read again: a restore or a read may have written it since the pass began.
	now, err := k.o.Store.KeptOf(p.ctx, row.SessionID)
	if err == nil {
		now.GoneAt = time.Time{}
		if gone {
			now.GoneAt = p.now
		}
		err = k.put(p.ctx, now)
	}
	if err != nil {
		p.fail(row.SessionID, row.AgentID, "couldn't record a transcript's state", err)
		return
	}
	p.rows[row.SessionID] = now
}

// going notes that c's transcript, last used at used, goes with no copy on
// the day Claude may delete it, and gone that it is gone. Only the current
// conversation of an agent on the board has a card to say it.
func (p *pass) going(c state.LocalConversation, used time.Time) {
	if c.OnBoard && c.Current {
		p.notes[c.SessionID] = state.TranscriptNote{Days: daysUntil(p.now, used.Add(p.period))}
	}
}

func (p *pass) gone(c state.LocalConversation) {
	if c.OnBoard && c.Current {
		p.notes[c.SessionID] = state.TranscriptNote{Gone: true}
	}
}

// daysUntil is how many days after now's local day at's is, 0 when it isn't.
func daysUntil(now, at time.Time) int {
	day := func(t time.Time) time.Time {
		y, m, d := t.In(now.Location()).Date()
		return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
	}
	return max(0, int(day(at).Sub(day(now))/(24*time.Hour)))
}

// copy copies l's transcript, if it fits under the cap beside every more
// valuable copy, the disk has room, and the pass may still read as much.
func (p *pass) copy(l looked) {
	k := p.k
	room := p.room(l)
	was, tried := k.tried[l.SessionID]
	tried = tried && was.size == l.file.Size && was.at.Equal(l.file.ModTime) && room <= was.room
	switch {
	case l.file.Size > k.limits.pass, room <= 0, tried:
		p.noRoom++
		p.going(l.LocalConversation, l.file.ModTime)
		return
	case p.read+l.file.Size > k.limits.pass:
		p.wait++ // the next pass copies it
		return
	}
	free, err := k.o.Free(k.o.Dir)
	if err != nil || free < l.file.Size+k.limits.spare {
		if err != nil {
			p.fail(l.SessionID, l.AgentID, "couldn't tell the disk's free space", err)
		}
		p.lowSpace = p.lowSpace || err == nil
		p.going(l.LocalConversation, l.file.ModTime)
		return
	}
	p.read += l.file.Size
	row, err := k.copy(p.ctx, l.SessionID, l.AgentID, l.file, room)
	switch {
	case err == nil:
		k.mended(l.SessionID)
		delete(k.tried, l.SessionID)
		p.rows[l.SessionID] = row
		p.copied++
		p.copiedBytes += row.StoredBytes
		p.fit()
	case errors.Is(err, errChanged), p.ctx.Err() != nil:
	case errors.Is(err, errNoRoom):
		k.tried[l.SessionID] = tooBig{size: l.file.Size, at: l.file.ModTime, room: room}
		p.noRoom++
		p.going(l.LocalConversation, l.file.ModTime)
	default:
		p.fail(l.SessionID, l.AgentID, "couldn't copy a transcript", err)
		p.going(l.LocalConversation, l.file.ModTime)
	}
}

// room is what the copies more valuable than l's leave it under the cap.
func (p *pass) room(l looked) int64 {
	room := p.set.MaxBytes()
	for session, row := range p.rows {
		if session != l.SessionID && compare(p.convs[session], row.SourceTime, l.LocalConversation, l.file.ModTime) < 0 {
			room -= row.StoredBytes
		}
	}
	return room
}

// fit drops the least valuable copies until those left are within the cap,
// once that is read.
func (p *pass) fit() {
	if !p.setRead {
		return
	}
	kept := make([]store.KeptTranscript, 0, len(p.rows))
	var total int64
	for _, row := range p.rows {
		kept, total = append(kept, row), total+row.StoredBytes
	}
	slices.SortFunc(kept, func(a, b store.KeptTranscript) int {
		return compare(p.convs[b.SessionID], b.SourceTime, p.convs[a.SessionID], a.SourceTime)
	})
	for _, row := range kept {
		if total <= p.set.MaxBytes() {
			return
		}
		if !p.drop(row) {
			continue
		}
		total -= row.StoredBytes
		p.capped++
		if c := p.convs[row.SessionID]; row.GoneAt.IsZero() {
			p.noRoom++
			p.going(c, row.SourceTime)
		} else {
			p.gone(c)
		}
		p.k.o.Log.Info("dropped a copy of a transcript, to keep the copies within transcripts: max:", "agent", row.AgentID, "bytes", row.StoredBytes)
	}
}

// rank orders conversations by what losing their transcripts costs: one a
// resume goes on from before one only to read, and first of all those of
// agents on the board.
func rank(c state.LocalConversation) int {
	switch {
	case c.OnBoard && c.Current:
		return 0
	case c.OnBoard:
		return 1
	case c.Current:
		return 2
	}
	return 3
}

// compare orders two transcripts, the more valuable first: by rank, then the
// lately used first.
func compare(a state.LocalConversation, aUsed time.Time, b state.LocalConversation, bUsed time.Time) int {
	return cmp.Or(cmp.Compare(rank(a), rank(b)), bUsed.Compare(aUsed), strings.Compare(a.SessionID, b.SessionID))
}

// drop deletes row's copy, reporting whether it did.
func (p *pass) drop(row store.KeptTranscript) bool {
	ok, err := p.k.drop(p.ctx, row.SessionID)
	if err != nil {
		p.fail(row.SessionID, row.AgentID, "couldn't delete a copy", err)
	}
	if ok {
		delete(p.rows, row.SessionID)
	}
	return ok
}

// fail records what went wrong with session's transcript in this pass.
func (p *pass) fail(session, agent, what string, err error) {
	if p.ctx.Err() != nil {
		return
	}
	p.failed[session] = true
	p.k.failed(session, agent, what, err, true)
}

// report keeps what the pass found for the status, and logs what it changed.
func (p *pass) report() {
	k := p.k
	k.statusMu.Lock()
	st := &k.status
	st.PeriodDays, st.PeriodSet, st.Unreadable = k.retention.Days, k.retention.Set, k.retention.Unreadable
	st.Keep, st.MaxBytes, st.SettingUnread = "", 0, !p.setRead
	if p.setRead {
		st.Keep, st.MaxBytes = p.set.Keeps(), p.set.MaxBytes()
	}
	agents := map[string]bool{}
	st.Copies, st.Bytes = len(p.rows), 0
	for _, row := range p.rows {
		agents[row.AgentID] = true
		st.Bytes += row.StoredBytes
	}
	st.Agents = len(agents)
	if p.capped > 0 && st.Dropped == 0 {
		st.DroppedSince = p.now
	}
	st.Dropped += p.capped
	st.NoRoom, st.LowSpace, st.LastPassAt = p.noRoom, p.lowSpace, p.now
	k.statusMu.Unlock()
	for session := range k.tried {
		if _, known := p.convs[session]; !known {
			delete(k.tried, session)
		}
	}
	if p.copied+p.dropped+p.capped+p.back+p.stale > 0 {
		k.o.Log.Info("transcripts kept", "copied", p.copied, "bytes", p.copiedBytes, "dropped", p.dropped+p.capped,
			"restored", p.back, "stale", p.stale, "waiting", p.wait)
	}
}
