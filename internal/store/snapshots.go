package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/jtprogru/afterlink/internal/source"
)

type Snapshot struct {
	ID, JobID, CreatedAt int64
	ArticleID            source.ArticleID
	Meta                 source.Metadata
	HTML, MD             Artifact
}

const snapshotSelect = `SELECT s.id,s.job_id,s.created_at,s.metadata,
	s.html_id,coalesce(h.kind,''),coalesce(h.key,''),coalesce(h.size,0),coalesce(h.sha256,''),coalesce(h.html_origin,''),
	coalesce(s.md_id,0),coalesce(m.kind,''),coalesce(m.key,''),coalesce(m.size,0),coalesce(m.sha256,''),coalesce(m.html_origin,'')
	FROM snapshots s LEFT JOIN artifacts h ON h.article_id=s.article_id AND h.id=s.html_id
	LEFT JOIN artifacts m ON m.article_id=s.article_id AND m.id=s.md_id
	WHERE s.article_id=?`

func scanSnapshot(row interface{ Scan(...any) error }, id source.ArticleID) (Snapshot, error) {
	s := Snapshot{ArticleID: id}
	var meta []byte
	h, m := &s.HTML, &s.MD
	err := row.Scan(&s.ID, &s.JobID, &s.CreatedAt, &meta,
		&h.ID, &h.Kind, &h.Key, &h.Size, &h.SHA256, &h.HTMLOrigin,
		&m.ID, &m.Kind, &m.Key, &m.Size, &m.SHA256, &m.HTMLOrigin)
	if errors.Is(err, sql.ErrNoRows) {
		return Snapshot{}, ErrNotFound
	}
	if err != nil {
		return Snapshot{}, err
	}
	// Keep IDs for damaged files: an absent format is 404, a broken one is 409.
	if json.Unmarshal(meta, &s.Meta) != nil {
		s.Meta = source.Metadata{}
		*h, *m = Artifact{ID: h.ID}, Artifact{ID: m.ID}
		return s, ErrConflict
	}
	h.ArticleID = id
	if h.Kind != "html" || h.Validate() != nil {
		*h = Artifact{ID: h.ID}
	}
	if m.ID != 0 {
		m.ArticleID = id
		if m.Kind != "md" || m.Validate() != nil {
			*m = Artifact{ID: m.ID}
		}
	}
	if h.Kind == "" && m.Kind == "" {
		return s, ErrConflict
	}
	return s, nil
}

func GetSnapshot(ctx context.Context, q Queryer, id source.ArticleID, snapshotID int64) (Snapshot, error) {
	if snapshotID == 0 {
		return scanSnapshot(q.QueryRowContext(ctx, snapshotSelect+` AND s.id=(SELECT current_snapshot_id FROM articles WHERE id=?)`, id, id), id)
	}
	return scanSnapshot(q.QueryRowContext(ctx, snapshotSelect+` AND s.id=?`, id, snapshotID), id)
}

func History(ctx context.Context, q Queryer, id source.ArticleID) ([]Snapshot, error) {
	rows, err := q.QueryContext(ctx, snapshotSelect+` ORDER BY s.id DESC`, id)
	if err != nil {
		return nil, err
	}
	defer closeRows(rows)
	var history []Snapshot
	for rows.Next() {
		snap, err := scanSnapshot(rows, id)
		// A damaged version still belongs in history; don't hide its neighbours.
		if err != nil && !errors.Is(err, ErrConflict) {
			return nil, err
		}
		history = append(history, snap)
	}
	return history, rows.Err()
}

// MarkCorrupt returns ErrConflict when publication won the race with file verification.
func (s *Store) MarkCorrupt(ctx context.Context, id source.ArticleID, snapshotID int64) error {
	return s.Write(ctx, func(tx *sql.Tx) error {
		var current int64
		err := tx.QueryRowContext(ctx, `UPDATE articles SET status='check' WHERE id=? AND current_snapshot_id=? RETURNING current_snapshot_id`, id, snapshotID).Scan(&current)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrConflict
		}
		return err
	})
}
