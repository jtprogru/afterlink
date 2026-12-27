package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"time"

	"github.com/jtprogru/afterlink/internal/source"
)

type Job struct {
	ID, BatchID, HTMLID, SnapshotID      int64
	ArticleID                            source.ArticleID
	Address                              source.Address
	Token, Stage, Operation, RedirectURL string
	Attempts, RedirectHops               int
}

func (s *Store) Enqueue(ctx context.Context, id source.ArticleID, operation string, htmlID, failedJobID, now int64) (int64, error) {
	var jobID int64
	err := s.Write(ctx, func(tx *sql.Tx) error {
		var err error
		jobID, err = EnqueueTx(ctx, tx, id, operation, htmlID, failedJobID, now)
		return err
	})
	if err != nil {
		return 0, err
	}
	return jobID, nil
}

func EnqueueTx(ctx context.Context, tx *sql.Tx, id source.ArticleID, operation string, htmlID, failedJobID, now int64) (int64, error) {
	return enqueue(ctx, tx, 0, id, operation, htmlID, failedJobID, now)
}

func AddJobTx(ctx context.Context, tx *sql.Tx, batchID int64, id source.ArticleID, operation string, htmlID, failedJobID, now int64) (int64, error) {
	if batchID <= 0 || operation == "retry" && failedJobID <= 0 {
		return 0, ErrInvalid
	}
	return enqueue(ctx, tx, batchID, id, operation, htmlID, failedJobID, now)
}

func enqueue(ctx context.Context, tx *sql.Tx, batchID int64, id source.ArticleID, operation string, htmlID, failedJobID, now int64) (int64, error) {
	switch operation {
	case "process", "rebuild", "images", "refresh", "retry", "browser":
	default:
		return 0, ErrInvalid
	}
	if (operation == "browser") != (htmlID != 0) || operation != "retry" && failedJobID != 0 {
		return 0, ErrInvalid
	}
	var local, active int64
	var status string
	err := tx.QueryRowContext(ctx, `SELECT coalesce(v.html_id,0),a.status,coalesce(j.id,0)
		FROM articles a LEFT JOIN snapshots v ON v.id=a.current_snapshot_id
		LEFT JOIN jobs j ON j.article_id=a.id AND j.state IN ('queued','running','retry_wait')
		WHERE a.id=?`, id).Scan(&local, &status, &active)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrNotFound
	}
	if err != nil {
		return 0, err
	}
	if active != 0 {
		if batchID != 0 || operation == "browser" {
			return 0, ErrConflict
		}
		return active, nil
	}
	if batchID != 0 && status == "check" {
		return 0, ErrConflict
	}
	if operation == "retry" {
		err = tx.QueryRowContext(ctx, `SELECT f.operation,coalesce(f.html_id,0) FROM library l JOIN jobs f ON f.id=l.retry_id
			WHERE l.id=? AND (?=0 OR f.id=?)`, id, failedJobID, failedJobID).Scan(&operation, &htmlID)
		if errors.Is(err, sql.ErrNoRows) {
			return 0, ErrConflict
		}
		if err != nil {
			return 0, err
		}
	}
	switch operation {
	case "browser":
		h, err := ArtifactByID(ctx, tx, id, htmlID)
		if err != nil {
			return 0, err
		}
		if h.Kind != "html" || h.HTMLOrigin != "manual" {
			return 0, ErrInvalid
		}
	case "rebuild", "images":
		if local == 0 || htmlID != 0 && htmlID != local {
			return 0, ErrConflict
		}
		htmlID = local
	case "process":
		if htmlID == 0 {
			htmlID = local
		}
	}
	if batchID == 0 {
		err = tx.QueryRowContext(ctx, `INSERT INTO batches(kind,created_at) VALUES('single',?) RETURNING id`, now).Scan(&batchID)
		if err != nil {
			return 0, err
		}
	}
	var jobID int64
	err = tx.QueryRowContext(ctx, `INSERT INTO jobs(article_id,batch_id,operation,html_id,updated_at)
		SELECT ?,id,?,nullif(?,0),? FROM batches WHERE id=? AND state='active' RETURNING id`, id, operation, htmlID, now, batchID).Scan(&jobID)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrConflict
	}
	return jobID, err
}

const leaseMS = 60_000

func jobMillis(now func() time.Time) int64 {
	if now == nil {
		now = time.Now
	}
	return now().UnixMilli()
}

func (s *Store) Heartbeat(ctx context.Context, now func() time.Time) error {
	return s.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO worker_status(id,heartbeat_at) VALUES(1,?)
			ON CONFLICT(id) DO UPDATE SET heartbeat_at=max(heartbeat_at,excluded.heartbeat_at)`, jobMillis(now))
		return err
	})
}

// Claim reclaims expired work under the writer lock. An empty Job means no work is due.
func (s *Store) Claim(ctx context.Context, now func() time.Time) (Job, error) {
	var j Job
	err := s.Write(ctx, func(tx *sql.Tx) error {
		ms := jobMillis(now)
		_, err := tx.ExecContext(ctx, `UPDATE jobs SET state='cancelled',token=NULL,lease_until=NULL,updated_at=?,redirect_url=NULL,redirect_hops=0
			WHERE state='running' AND lease_until<=? AND batch_id IN (SELECT id FROM batches WHERE state='stopped')`, ms, ms)
		if err != nil {
			return err
		}
		err = tx.QueryRowContext(ctx, `SELECT j.id,j.article_id,j.batch_id,j.operation,j.stage,j.attempts,coalesce(j.html_id,0),
			coalesce(j.redirect_url,''),j.redirect_hops,a.adapter,a.external_key,a.url,coalesce(a.current_snapshot_id,0)
			FROM jobs j JOIN articles a ON a.id=j.article_id JOIN batches b ON b.id=j.batch_id
			WHERE b.state='active' AND j.state IN ('queued','retry_wait','running') AND j.next_at<=?
			AND (j.lease_until IS NULL OR j.lease_until<=?)
			AND (b.kind='single' OR j.html_id IS NOT NULL OR NOT EXISTS (SELECT 1 FROM http_limits WHERE key=a.adapter AND until>?))
			ORDER BY j.id LIMIT 1`, ms, ms, ms).Scan(&j.ID, &j.ArticleID, &j.BatchID, &j.Operation, &j.Stage, &j.Attempts, &j.HTMLID,
			&j.RedirectURL, &j.RedirectHops, &j.Address.Adapter, &j.Address.ExternalKey, &j.Address.URL, &j.SnapshotID)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if j.Address.ArticleID() != j.ArticleID {
			return ErrConflict
		}
		j.Token = rand.Text()
		_, err = tx.ExecContext(ctx, `UPDATE jobs SET state='running',token=?,lease_until=?,next_at=0,updated_at=? WHERE id=?`, j.Token, ms+leaseMS, ms, j.ID)
		return err
	})
	if err != nil {
		return Job{}, err
	}
	return j, nil
}

// The caller holds BEGIN IMMEDIATE until all changes for this lease commit.
func checkLease(ctx context.Context, tx *sql.Tx, j Job, ms int64) error {
	var ok bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM jobs WHERE id=? AND article_id=? AND batch_id=? AND operation=?
		AND state='running' AND token=? AND lease_until>?)`, j.ID, j.ArticleID, j.BatchID, j.Operation, j.Token, ms).Scan(&ok)
	if err != nil {
		return err
	}
	if !ok {
		return ErrLease
	}
	return nil
}

func (s *Store) writeJob(ctx context.Context, j Job, now func() time.Time, fn func(*sql.Tx, int64) error) error {
	return s.Write(ctx, func(tx *sql.Tx) error {
		ms := jobMillis(now)
		if err := checkLease(ctx, tx, j, ms); err != nil {
			return err
		}
		return fn(tx, ms)
	})
}

func (s *Store) Renew(ctx context.Context, j Job, now func() time.Time) error {
	return s.writeJob(ctx, j, now, func(tx *sql.Tx, ms int64) error {
		_, err := tx.ExecContext(ctx, `UPDATE jobs SET lease_until=?,updated_at=? WHERE id=?`, ms+leaseMS, ms, j.ID)
		return err
	})
}

func (s *Store) Stage(ctx context.Context, j Job, stage string, now func() time.Time) error {
	switch stage {
	case "verify", "convert", "illustrations", "images", "publish":
	default:
		return ErrInvalid
	}
	return s.writeJob(ctx, j, now, func(tx *sql.Tx, ms int64) error {
		_, err := tx.ExecContext(ctx, `UPDATE jobs SET stage=?,updated_at=? WHERE id=?`, stage, ms, j.ID)
		return err
	})
}

// AuthorizeJob shares the HTTP reservation transaction. Redirects and images do not start an attempt.
func AuthorizeJob(ctx context.Context, tx *sql.Tx, j Job, first bool, ms int64) error {
	if err := checkLease(ctx, tx, j, ms); err != nil {
		return err
	}
	if !first {
		if j.HTMLID != 0 {
			return nil
		}
		// Consume a saved hop with the reservation, even if the worker dies before the GET.
		_, err := tx.ExecContext(ctx, `UPDATE jobs SET redirect_url=NULL,redirect_hops=0,updated_at=?
			WHERE id=? AND redirect_url IS NOT NULL`, ms, j.ID)
		return err
	}
	var attempts int
	err := tx.QueryRowContext(ctx, `UPDATE jobs SET attempts=attempts+1,stage='download',updated_at=?
		WHERE id=? AND attempts=? AND html_id IS NULL AND redirect_url IS NULL AND operation IN ('process','refresh') RETURNING attempts`, ms, j.ID, j.Attempts).Scan(&attempts)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrConflict
	}
	return err
}

func (s *Store) RecordCheck(ctx context.Context, j Job, reason string, unavailable bool, now func() time.Time) error {
	return s.writeJob(ctx, j, now, func(tx *sql.Tx, ms int64) error {
		return recordCheck(ctx, tx, j, ms, reason, unavailable)
	})
}

func recordCheck(ctx context.Context, tx *sql.Tx, j Job, ms int64, reason string, unavailable bool) error {
	if j.HTMLID != 0 || j.Operation != "process" && j.Operation != "refresh" {
		return ErrInvalid
	}
	_, err := tx.ExecContext(ctx, `UPDATE jobs SET stage='download',redirect_url=NULL,redirect_hops=0,updated_at=? WHERE id=?`, ms, j.ID)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE articles SET checked_at=?,check_error=nullif(?,''),unavailable_since=CASE
			WHEN ?='' THEN NULL WHEN ? THEN coalesce(unavailable_since,?) ELSE unavailable_since END WHERE id=?`, ms, reason, reason, unavailable, ms, j.ArticleID)
	return err
}

// FailDownload commits the source check and terminal state under the same lease.
func (s *Store) FailDownload(ctx context.Context, j Job, reason string, unavailable, temporary bool, now func() time.Time) error {
	return s.writeJob(ctx, j, now, func(tx *sql.Tx, ms int64) error {
		if err := recordCheck(ctx, tx, j, ms, reason, unavailable); err != nil {
			return err
		}
		return failJob(ctx, tx, j, ms, reason, unavailable || temporary)
	})
}

func (s *Store) Wait(ctx context.Context, j Job, nextAt int64, redirectURL string, hops int, now func() time.Time) error {
	_, err := s.DeferJob(ctx, j, "", nextAt, redirectURL, hops, now)
	return err
}

func (s *Store) Retry(ctx context.Context, j Job, reason string, nextAt int64, now func() time.Time) error {
	_, err := s.DeferJob(ctx, j, reason, nextAt, "", 0, now)
	return err
}

// DeferJob сообщает, отменила ли остановленная партия задание вместо ожидания.
func (s *Store) DeferJob(ctx context.Context, j Job, reason string, nextAt int64, redirectURL string, hops int, now func() time.Time) (bool, error) {
	if redirectURL != "" {
		addr, err := source.Resolve(redirectURL)
		if reason != "" || err != nil || addr.ArticleID() != j.ArticleID || !addr.SameArticle(j.Address) || hops < 1 || hops > 3 {
			return false, ErrInvalid
		}
		redirectURL = addr.URL
	} else if hops != 0 {
		return false, ErrInvalid
	}
	var stopped bool
	err := s.writeJob(ctx, j, now, func(tx *sql.Tx, ms int64) error {
		// A throttle spends no GET. A failed GET and its Retry-After must commit together.
		if reason != "" {
			if err := recordCheck(ctx, tx, j, ms, reason, false); err != nil {
				return err
			}
		}
		if err := tx.QueryRowContext(ctx, `SELECT state='stopped' FROM batches WHERE id=?`, j.BatchID).Scan(&stopped); err != nil {
			return err
		}
		state := "retry_wait"
		if stopped {
			state, nextAt, redirectURL, hops = "cancelled", 0, "", 0
		}
		_, err := tx.ExecContext(ctx, `UPDATE jobs SET state=?,next_at=?,error=nullif(?,''),redirect_url=nullif(?,''),redirect_hops=?,
			token=NULL,lease_until=NULL,updated_at=? WHERE id=?`, state, nextAt, reason, redirectURL, hops, ms, j.ID)
		return err
	})
	return stopped && err == nil, err
}

func (s *Store) Fail(ctx context.Context, j Job, reason string, sourceFailure bool, now func() time.Time) error {
	return s.writeJob(ctx, j, now, func(tx *sql.Tx, ms int64) error {
		return failJob(ctx, tx, j, ms, reason, sourceFailure)
	})
}

// FailCorrupt never marks the current edition for a broken replacement checkpoint.
func (s *Store) FailCorrupt(ctx context.Context, j Job, reason string, now func() time.Time) error {
	return s.writeJob(ctx, j, now, func(tx *sql.Tx, ms int64) error {
		if j.HTMLID == 0 {
			return ErrInvalid
		}
		_, err := tx.ExecContext(ctx, `UPDATE articles SET status='check' WHERE id=? AND current_snapshot_id=?
			AND EXISTS (SELECT 1 FROM snapshots WHERE id=articles.current_snapshot_id AND html_id=?)`, j.ArticleID, j.SnapshotID, j.HTMLID)
		if err != nil {
			return err
		}
		return failJob(ctx, tx, j, ms, reason, false)
	})
}

func failJob(ctx context.Context, tx *sql.Tx, j Job, ms int64, reason string, sourceFailure bool) error {
	if err := checkVersion(ctx, tx, j); err != nil {
		return err
	}
	if reason == "" || sourceFailure && (j.HTMLID != 0 || j.Operation != "refresh" && j.Operation != "process") {
		return ErrInvalid
	}
	if j.Operation != "images" {
		_, err := tx.ExecContext(ctx, `UPDATE articles SET error=?,updated_at=? WHERE id=? AND NOT
			(? AND EXISTS (SELECT 1 FROM library WHERE id=? AND manual_pair))`, reason, ms, j.ArticleID, sourceFailure && j.Operation == "refresh", j.ArticleID)
		if err != nil {
			return err
		}
	}
	return finishJob(ctx, tx, j, ms, reason, sourceFailure, "")
}

func finishJob(ctx context.Context, tx *sql.Tx, j Job, ms int64, reason string, sourceFailure bool, warning string) error {
	_, err := tx.ExecContext(ctx, `UPDATE jobs SET state=CASE WHEN ?='' THEN 'succeeded' ELSE 'failed' END,
		stage=CASE WHEN ?='' THEN 'done' ELSE stage END,error=nullif(?,''),source_failure=?,warning=nullif(?,''),
		token=NULL,lease_until=NULL,redirect_url=NULL,redirect_hops=0,updated_at=? WHERE id=?`, reason, reason, reason, sourceFailure, warning, ms, j.ID)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE batches SET state='done' WHERE id=? AND state!='stopped' AND NOT EXISTS
		(SELECT 1 FROM jobs WHERE batch_id=batches.id AND state IN ('queued','running','retry_wait'))`, j.BatchID)
	return err
}
