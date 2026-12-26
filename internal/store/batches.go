package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"

	"github.com/jtprogru/afterlink/internal/source"
)

type BatchArticle struct {
	ArticleID        source.ArticleID
	Seq, FailedJobID int64
	Title            string
}

type BatchPreview struct {
	Count, Requests, Missing   int64
	Busy, Check, Failed, Saved int
	Mixed                      bool
	Fingerprint                string
	Retries                    []BatchArticle
	Waiting                    []BatchArticle
	Cursor                     int64
}

const batchCandidates = `SELECT id,seq,adapter,html_id,busy,status,has_error,retry_id,CASE WHEN retry_id>0 THEN title ELSE '' END
	FROM library WHERE seq>? ORDER BY seq`

// The timer and manual confirmation use the same eligibility rules as the preview.
func batchPreview(ctx context.Context, q Queryer, after, limit int64) (BatchPreview, error) {
	rows, err := q.QueryContext(ctx, batchCandidates, after)
	if err != nil {
		return BatchPreview{Cursor: after}, err
	}
	defer closeRows(rows)
	return BatchCandidates(rows, after, limit)
}

// BatchCandidates reads the batchCandidates columns in ascending seq order. The caller closes rows.
func BatchCandidates(rows interface {
	Next() bool
	Scan(...any) error
	Err() error
}, after, limit int64) (BatchPreview, error) {
	p := BatchPreview{Cursor: after}
	fingerprint := sha256.New()
	var domain string
	for rows.Next() {
		var a BatchArticle
		var adapter, category string
		var busy, failed bool
		var htmlID int64
		if err := rows.Scan(&a.ArticleID, &a.Seq, &adapter, &htmlID, &busy, &category, &failed, &a.FailedJobID, &a.Title); err != nil {
			return p, err
		}
		if limit == 0 || p.Count < limit {
			p.Cursor = a.Seq
		}
		switch {
		case busy:
			p.Busy++
		case category == "check":
			p.Check++
		case category == "missing":
			p.Missing++
		case failed:
			p.Failed++
			if a.FailedJobID != 0 {
				p.Retries = append(p.Retries, a)
			}
		case category == "saved":
			p.Saved++
		case limit == 0 || p.Count < limit:
			p.Count++
			p.Waiting = append(p.Waiting, a)
			if _, err := fmt.Fprintf(fingerprint, "process:%s:%d:%d\n", a.ArticleID, a.Seq, htmlID); err != nil {
				return p, err
			}
			if htmlID == 0 {
				p.Requests++
				if domain != "" && domain != adapter {
					p.Mixed = true
				}
				domain = adapter
			}
		}
	}
	p.Fingerprint = hex.EncodeToString(fingerprint.Sum(nil))
	return p, rows.Err()
}

func createBatch(ctx context.Context, tx *sql.Tx, kind string, articles []BatchArticle, now int64) (int64, error) {
	var id int64
	err := tx.QueryRowContext(ctx, `INSERT INTO batches(kind,created_at) VALUES (?,?) RETURNING id`, kind, now).Scan(&id)
	if err != nil {
		return 0, err
	}
	for _, a := range articles {
		operation := "process"
		if a.FailedJobID != 0 {
			operation = "retry"
		}
		if _, err := AddJobTx(ctx, tx, id, a.ArticleID, operation, 0, a.FailedJobID, now); err != nil {
			return 0, err
		}
	}
	return id, nil
}

func (s *Store) StartBatch(ctx context.Context, count int64, fingerprint string, now int64) (int64, error) {
	if count < 1 {
		return 0, ErrInvalid
	}
	var id int64
	err := s.Write(ctx, func(tx *sql.Tx) error {
		p, err := batchPreview(ctx, tx, 0, count)
		if err != nil {
			return err
		}
		if p.Count != count || p.Fingerprint != fingerprint {
			return ErrConflict
		}
		id, err = createBatch(ctx, tx, "manual", p.Waiting, now)
		return err
	})
	if err != nil {
		return 0, err
	}
	return id, nil
}

func (p BatchPreview) SelectedRetries(selected map[source.ArticleID]int64) ([]BatchArticle, error) {
	if len(selected) == 0 {
		return nil, ErrInvalid
	}
	var retry []BatchArticle
	for _, a := range p.Retries {
		if selected[a.ArticleID] == a.FailedJobID {
			retry = append(retry, a)
		}
	}
	if len(retry) != len(selected) {
		return nil, ErrConflict
	}
	return retry, nil
}

func (s *Store) RetryBatch(ctx context.Context, selected map[source.ArticleID]int64, now int64) (int64, error) {
	if len(selected) == 0 {
		return 0, ErrInvalid
	}
	var id int64
	err := s.Write(ctx, func(tx *sql.Tx) error {
		p, err := batchPreview(ctx, tx, 0, 0)
		if err != nil {
			return err
		}
		retry, err := p.SelectedRetries(selected)
		if err != nil {
			return err
		}
		id, err = createBatch(ctx, tx, "retry", retry, now)
		return err
	})
	if err != nil {
		return 0, err
	}
	return id, nil
}

func (s *Store) ControlBatch(ctx context.Context, id int64, action string, now int64) error {
	return s.Write(ctx, func(tx *sql.Tx) error {
		var state string
		err := tx.QueryRowContext(ctx, `SELECT state FROM batches WHERE id=?`, id).Scan(&state)
		if err == sql.ErrNoRows {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		switch {
		case action == "pause" && state == "active":
			state = "paused"
		case action == "resume" && state == "paused":
			state = "active"
		case action == "stop" && (state == "active" || state == "paused"):
			state = "stopped"
			if _, err := tx.ExecContext(ctx, `UPDATE jobs SET state='cancelled',updated_at=?,next_at=0,redirect_url=NULL,redirect_hops=0
				WHERE batch_id=? AND state IN ('queued','retry_wait')`, now, id); err != nil {
				return err
			}
		default:
			return ErrConflict
		}
		_, err = tx.ExecContext(ctx, `UPDATE batches SET state=? WHERE id=?`, state, id)
		return err
	})
}
