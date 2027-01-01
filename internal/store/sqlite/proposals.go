package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/store"
)

var _ store.Proposals = (*DB)(nil)

const proposalColumns = `id, agent_id, kind, target, payload, hash, why, evidence, by, ref, card_version, against, state, detail,
	superseded_by, scrubbed, made_at, expires_at, ended_at`

// scanProposal scans proposalColumns.
func scanProposal(s scanner) (store.Proposal, error) {
	var (
		p               store.Proposal
		agent           sql.NullString
		kind, by, state string
		evidence        string
		made, expires   int64
		ended           sql.NullInt64
	)
	if err := s.Scan(&p.ID, &agent, &kind, &p.Target, &p.Payload, &p.Hash, &p.Why, &evidence, &by, &p.Ref, &p.CardVersion,
		&p.Against, &state, &p.Detail, &p.SupersededBy, &p.Scrubbed, &made, &expires, &ended); err != nil {
		return store.Proposal{}, err
	}
	if err := json.Unmarshal([]byte(evidence), &p.Evidence); err != nil {
		return store.Proposal{}, fmt.Errorf("proposal %s's evidence: %w", p.ID, err)
	}
	p.AgentID, p.Kind, p.By, p.State = agent.String, model.ProposalKind(kind), model.Author(by), model.ProposalState(state)
	p.MadeAt, p.ExpiresAt = fromMS(made), fromMS(expires)
	if ended.Valid {
		p.EndedAt = fromMS(ended.Int64)
	}
	return p, nil
}

// proposals runs query and scans its proposals; what names the read in
// errors.
func (d *DB) proposals(ctx context.Context, what, query string, args ...any) ([]store.Proposal, error) {
	rows, err := d.reader.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	defer rows.Close()
	out := []store.Proposal{}
	for rows.Next() {
		p, err := scanProposal(rows)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", what, err)
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	return out, nil
}

func (d *DB) OpenProposals(ctx context.Context) ([]store.Proposal, error) {
	return d.proposals(ctx, "load the open proposals", `SELECT `+proposalColumns+` FROM proposals WHERE state = 'open'
		ORDER BY made_at, id`)
}

func (d *DB) Proposal(ctx context.Context, id string) (store.Proposal, error) {
	p, err := scanProposal(d.reader.QueryRowContext(ctx, `SELECT `+proposalColumns+` FROM proposals WHERE id = ?`, id))
	if err != nil {
		return store.Proposal{}, notFound(err, "proposal "+id)
	}
	return p, nil
}

// ProposalList reads a page newest first, by when each was made and then
// its id, so a page never splits proposals made in the same millisecond.
func (d *DB) ProposalList(ctx context.Context, state, agent, before string, limit int) ([]store.Proposal, error) {
	var where []string
	var args []any
	switch state {
	case model.ProposalsOpen:
		where = append(where, `state = 'open'`)
	case model.ProposalsEnded:
		where = append(where, `state <> 'open'`)
	}
	if agent != "" {
		where, args = append(where, `agent_id = ?`), append(args, agent)
	}
	if before != "" {
		var at int64
		if err := d.reader.QueryRowContext(ctx, `SELECT made_at FROM proposals WHERE id = ?`, before).Scan(&at); err != nil {
			return nil, notFound(err, "proposal "+before)
		}
		where, args = append(where, `(made_at, id) < (?, ?)`), append(args, at, before)
	}
	query := `SELECT ` + proposalColumns + ` FROM proposals`
	if len(where) > 0 {
		query += ` WHERE ` + strings.Join(where, ` AND `)
	}
	return d.proposals(ctx, "load the proposals", query+` ORDER BY made_at DESC, id DESC LIMIT ?`, append(args, limit)...)
}

func (d *DB) ProposalsMade(ctx context.Context, since time.Time) (int, error) {
	var n int
	if err := d.reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM proposals WHERE made_at >= ?`, ms(since)).Scan(&n); err != nil {
		return 0, fmt.Errorf("count the proposals made: %w", err)
	}
	return n, nil
}

func (d *DB) Declined(ctx context.Context, hash string, since time.Time) (time.Time, error) {
	var at sql.NullInt64
	err := d.reader.QueryRowContext(ctx, `SELECT MAX(ended_at) FROM proposals WHERE hash = ? AND ended_at >= ? AND state = 'declined'`,
		hash, ms(since)).Scan(&at)
	if err != nil {
		return time.Time{}, fmt.Errorf("read when a proposal was declined: %w", err)
	}
	if !at.Valid {
		return time.Time{}, nil
	}
	return fromMS(at.Int64), nil
}

func (d *DB) Answered(ctx context.Context, hash string) (model.ProposalState, time.Time, error) {
	var (
		state string
		at    int64
	)
	err := d.reader.QueryRowContext(ctx, `SELECT state, ended_at FROM proposals WHERE hash = ? AND state IN ('accepted', 'declined')
		ORDER BY ended_at DESC LIMIT 1`, hash).Scan(&state, &at)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return "", time.Time{}, nil
	case err != nil:
		return "", time.Time{}, fmt.Errorf("read how a proposal was answered: %w", err)
	}
	return model.ProposalState(state), fromMS(at), nil
}

func (d *DB) ProposalTallies(ctx context.Context, from, to time.Time) ([]store.ProposalTally, error) {
	const what = "count the proposals"
	rows, err := d.reader.QueryContext(ctx, `SELECT kind, state, COUNT(*) FROM proposals WHERE made_at >= ? AND made_at < ?
		GROUP BY kind, state ORDER BY kind`, ms(from), ms(to))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	defer rows.Close()
	var out []store.ProposalTally
	for rows.Next() {
		var (
			kind, state string
			n           int
		)
		if err := rows.Scan(&kind, &state, &n); err != nil {
			return nil, fmt.Errorf("%s: %w", what, err)
		}
		if len(out) == 0 || out[len(out)-1].Kind != model.ProposalKind(kind) {
			out = append(out, store.ProposalTally{Kind: model.ProposalKind(kind), ByState: map[model.ProposalState]int{}})
		}
		out[len(out)-1].ByState[model.ProposalState(state)] = n
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	return out, nil
}

func (d *DB) DeskCardWrites(ctx context.Context, since time.Time) (int, error) {
	var n int
	err := d.reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM events WHERE at >= ? AND type = ? AND source = ?
		AND json_extract(payload, '$.desk') = 1`, ms(since), store.EventCard, string(store.SourceChief)).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("count the desk's card writes: %w", err)
	}
	return n, nil
}

func (d *DB) EventsAt(ctx context.Context, seqs []int64) ([]store.Event, error) {
	if len(seqs) == 0 {
		return nil, nil
	}
	marks, args := inList(seqs)
	return d.events(ctx, "load events by seq", `SELECT seq, at, source, type, agent_id, session_id, payload FROM events
		WHERE seq IN (`+marks+`) ORDER BY seq`, args...)
}

func (d *DB) CardFieldsOf(ctx context.Context, agentIDs []string) (map[string][]store.CardField, error) {
	out := map[string][]store.CardField{}
	if len(agentIDs) == 0 {
		return out, nil
	}
	const what = "load the cards of the proposals' agents"
	marks, args := inList(agentIDs)
	query := `SELECT agent_id, field, value, author, at, version FROM card_fields WHERE agent_id IN (` + marks + `)` //nolint:gosec // G202: placeholders alone, the ids its arguments
	rows, err := d.reader.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			id, author string
			at         int64
			f          store.CardField
		)
		if err := rows.Scan(&id, &f.Name, &f.Value, &author, &at, &f.Version); err != nil {
			return nil, fmt.Errorf("%s: %w", what, err)
		}
		f.By, f.At = model.Author(author), fromMS(at)
		out[id] = append(out[id], f)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	return out, nil
}

// inList is the placeholders of an IN list of vs, and its arguments.
func inList[V any](vs []V) (string, []any) {
	args := make([]any, len(vs))
	for i, v := range vs {
		args[i] = v
	}
	return strings.TrimSuffix(strings.Repeat("?, ", len(vs)), ", "), args
}

func (t txn) PutProposal(p store.Proposal) error {
	evidence, err := json.Marshal(nonNilSeqs(p.Evidence))
	if err != nil {
		return fmt.Errorf("save proposal %s: %w", p.ID, err)
	}
	agent := sql.NullString{String: p.AgentID, Valid: p.AgentID != ""}
	_, err = t.exec("save proposal "+p.ID, `INSERT INTO proposals (`+proposalColumns+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (id) DO UPDATE SET
			payload = CASE excluded.payload WHEN '{}' THEN '{}' ELSE payload END,
			why = CASE excluded.why WHEN '' THEN '' ELSE why END, state = excluded.state, detail = excluded.detail, superseded_by = excluded.superseded_by, ended_at = excluded.ended_at`,
		p.ID, agent, string(p.Kind), p.Target, p.Payload, p.Hash, p.Why, string(evidence), string(p.By), p.Ref, p.CardVersion,
		p.Against, string(p.State), p.Detail, p.SupersededBy, p.Scrubbed, ms(p.MadeAt), ms(p.ExpiresAt), nullMS(p.EndedAt))
	return err
}

// nonNilSeqs is seqs, an empty list for none.
func nonNilSeqs(seqs []int64) []int64 {
	if seqs == nil {
		return []int64{}
	}
	return seqs
}
