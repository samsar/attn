package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/samsar/attn/internal/store"
)

var _ store.KeptTranscripts = (*DB)(nil)

const selectKept = `SELECT session_id, agent_id, dir, bytes, stored_bytes, sha256, source_mtime, kept_at, gone_at, restored_at
	FROM kept_transcripts`

// scanKept scans selectKept's columns.
func scanKept(s scanner) (store.KeptTranscript, error) {
	var (
		k              store.KeptTranscript
		source, kept   int64
		gone, restored sql.NullInt64
	)
	if err := s.Scan(&k.SessionID, &k.AgentID, &k.Dir, &k.Bytes, &k.StoredBytes, &k.SHA256, &source, &kept, &gone, &restored); err != nil {
		return store.KeptTranscript{}, err
	}
	k.SourceTime, k.KeptAt = time.Unix(0, source), fromMS(kept)
	if gone.Valid {
		k.GoneAt = fromMS(gone.Int64)
	}
	if restored.Valid {
		k.RestoredAt = fromMS(restored.Int64)
	}
	return k, nil
}

func (d *DB) Kept(ctx context.Context) ([]store.KeptTranscript, error) {
	const what = "load the transcripts attn keeps"
	rows, err := d.reader.QueryContext(ctx, selectKept+` ORDER BY session_id`)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	defer rows.Close()
	var out []store.KeptTranscript
	for rows.Next() {
		k, err := scanKept(rows)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", what, err)
		}
		out = append(out, k)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	return out, nil
}

func (d *DB) KeptOf(ctx context.Context, sessionID string) (store.KeptTranscript, error) {
	k, err := scanKept(d.reader.QueryRowContext(ctx, selectKept+` WHERE session_id = ?`, sessionID))
	if err != nil {
		return store.KeptTranscript{}, notFound(err, "a kept transcript")
	}
	return k, nil
}

func (t txn) PutKeptTranscript(k store.KeptTranscript) error {
	_, err := t.exec("save a kept transcript", `INSERT INTO kept_transcripts
		(session_id, agent_id, dir, bytes, stored_bytes, sha256, source_mtime, kept_at, gone_at, restored_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (session_id) DO UPDATE SET agent_id = excluded.agent_id, dir = excluded.dir, bytes = excluded.bytes,
			stored_bytes = excluded.stored_bytes, sha256 = excluded.sha256, source_mtime = excluded.source_mtime,
			kept_at = excluded.kept_at, gone_at = excluded.gone_at, restored_at = excluded.restored_at`,
		k.SessionID, k.AgentID, k.Dir, k.Bytes, k.StoredBytes, k.SHA256, k.SourceTime.UnixNano(), ms(k.KeptAt), nullMS(k.GoneAt), nullMS(k.RestoredAt))
	return err
}

func (t txn) DropKeptTranscript(sessionID string) error {
	_, err := t.exec("forget a kept transcript", `DELETE FROM kept_transcripts WHERE session_id = ?`, sessionID)
	return err
}
