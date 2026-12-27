package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/jtprogru/afterlink/internal/source"
)

type ArticleCard struct {
	ID                                     source.ArticleID
	Address                                source.Address
	Meta                                   source.Metadata
	Origin, Status, Error, CheckError      string
	Seq, CreatedAt, UpdatedAt              int64
	CheckedAt, UnavailableSince, Heartbeat *int64
	ManualPair, Busy, Paused, MissingCopy  bool
	Latest                                 CardJob
	RetryID                                int64
	RetryStage, RetryError                 string
	Current                                Snapshot
	History                                []Snapshot
	Subscriptions                          []LibrarySubscription
}

type CardJob struct {
	ID, BatchID, HTMLID, UpdatedAt, NextAt  int64
	Attempts                                int
	Operation, Stage, State, Error, Warning string
	SourceFailure, ResumeUpload             bool
}

func validCardAddress(id source.ArticleID, addr source.Address) bool {
	resolved, err := source.Resolve(addr.URL)
	return err == nil && resolved == addr && addr.ArticleID() == id
}

func (s *Store) ArticleTarget(ctx context.Context, id source.ArticleID) (source.Address, int64, bool, error) {
	var a source.Address
	var current int64
	var busy bool
	err := s.DB.QueryRowContext(ctx, `SELECT adapter,external_key,url,coalesce(current_snapshot_id,0),
		EXISTS(SELECT 1 FROM jobs WHERE article_id=articles.id AND state IN ('queued','running','retry_wait'))
		FROM articles WHERE id=?`, id).Scan(&a.Adapter, &a.ExternalKey, &a.URL, &current, &busy)
	if err == nil && !validCardAddress(id, a) {
		err = ErrConflict
	}
	return a, current, busy, err
}

// Read the projection, last attempt, history and provenance in a single SQLite snapshot.
func (s *Store) Card(ctx context.Context, id source.ArticleID) (ArticleCard, error) {
	c := ArticleCard{ID: id}
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return c, err
	}
	defer func() { _ = tx.Rollback() }()
	var hubs, labels []byte
	var current int64
	a, m := &c.Address, &c.Meta
	err = tx.QueryRowContext(ctx, `SELECT l.adapter,l.external_key,l.url,l.origin,l.status,l.created_at,l.updated_at,l.seq,
		l.title,l.author,coalesce(l.published_at,''),coalesce(l.modified_at,''),l.hubs,l.labels,l.complexity,
		l.checked_at,l.unavailable_since,coalesce(l.error,''),coalesce(l.check_error,''),
		coalesce(l.current_snapshot_id,0),l.manual_pair,l.busy,l.paused,l.retry_id,
		coalesce(r.stage,''),coalesce(r.error,''),(SELECT heartbeat_at FROM worker_status WHERE id=1)
		FROM library l LEFT JOIN jobs r ON r.id=l.retry_id WHERE l.id=?`, id).Scan(
		&a.Adapter, &a.ExternalKey, &a.URL, &c.Origin, &c.Status, &c.CreatedAt, &c.UpdatedAt, &c.Seq,
		&m.Title, &m.Author, &m.PublishedAt, &m.ModifiedAt, &hubs, &labels, &m.Complexity,
		&c.CheckedAt, &c.UnavailableSince, &c.Error, &c.CheckError, &current, &c.ManualPair, &c.Busy, &c.Paused,
		&c.RetryID, &c.RetryStage, &c.RetryError, &c.Heartbeat)
	if err != nil {
		return c, err
	}
	if !validCardAddress(id, *a) || json.Unmarshal(hubs, &m.Hubs) != nil || json.Unmarshal(labels, &m.Labels) != nil {
		return c, ErrConflict
	}
	j := &c.Latest
	err = tx.QueryRowContext(ctx, `SELECT id,batch_id,coalesce(html_id,0),updated_at,next_at,attempts,operation,stage,state,
		coalesce(error,''),coalesce(warning,''),source_failure FROM jobs WHERE article_id=? ORDER BY id DESC LIMIT 1`, id).Scan(
		&j.ID, &j.BatchID, &j.HTMLID, &j.UpdatedAt, &j.NextAt, &j.Attempts, &j.Operation, &j.Stage, &j.State, &j.Error, &j.Warning, &j.SourceFailure)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return c, err
	}
	c.History, err = History(ctx, tx, id)
	if err != nil {
		return c, err
	}
	for _, v := range c.History {
		if v.ID == current {
			c.Current = v
			break
		}
	}
	if current != c.Current.ID {
		return c, ErrConflict
	}
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT sub.subscription_id,s.name FROM discoveries d
		JOIN discovery_origins o USING(discovery_id) JOIN subscriptions sub USING(subscription_id)
		JOIN sources s USING(source_id) WHERE d.article_id=? ORDER BY s.name,sub.subscription_id`, id)
	if err != nil {
		return c, err
	}
	defer closeRows(rows)
	for rows.Next() {
		var sub LibrarySubscription
		if err := rows.Scan(&sub.ID, &sub.Name); err != nil {
			return c, err
		}
		c.Subscriptions = append(c.Subscriptions, sub)
	}
	if err := rows.Err(); err != nil {
		return c, err
	}
	return c, tx.Commit()
}

func (s *Store) EnqueueBrowser(ctx context.Context, html Artifact, now int64) error {
	_, err := s.EnqueueCard(ctx, html.ArticleID, "browser", 0, 0, &html, now)
	return err
}

// Check the displayed revision under the same writer lock as the job and upload descriptor.
func (s *Store) EnqueueCard(ctx context.Context, id source.ArticleID, mode string, failed, expected int64, upload *Artifact, now int64) (int64, error) {
	return s.enqueueCard(ctx, id, mode, failed, expected, upload, now, false)
}

// EnqueueCheckedCard требует точного снимка (0 — копии ещё нет) и свободной карточки.
func (s *Store) EnqueueCheckedCard(ctx context.Context, id source.ArticleID, mode string, failed, expected int64, upload *Artifact, now int64) (int64, error) {
	return s.enqueueCard(ctx, id, mode, failed, expected, upload, now, true)
}

func (s *Store) enqueueCard(ctx context.Context, id source.ArticleID, mode string, failed, expected int64, upload *Artifact, now int64, checked bool) (int64, error) {
	var jobID int64
	err := s.Write(ctx, func(tx *sql.Tx) error {
		if checked {
			var available bool
			err := tx.QueryRowContext(ctx, `SELECT NOT busy AND coalesce(current_snapshot_id,0)=?
				AND (? != 'process' OR (md_id=0 AND status!='check' AND retry_id=0)) FROM library WHERE id=?`, expected, mode, id).Scan(&available)
			if err != nil {
				return err
			}
			if !available {
				return ErrConflict
			}
		} else if expected != 0 {
			var current bool
			if err := tx.QueryRowContext(ctx, `SELECT current_snapshot_id IS ? FROM articles WHERE id=?`, expected, id).Scan(&current); err != nil {
				return err
			}
			if !current {
				return ErrConflict
			}
		}
		var htmlID int64
		if upload != nil {
			if mode != "browser" || upload.ArticleID != id || upload.Kind != "html" || upload.HTMLOrigin != "manual" {
				return ErrInvalid
			}
			var err error
			htmlID, err = InsertArtifact(ctx, tx, *upload)
			if err != nil {
				return err
			}
		}
		var err error
		jobID, err = EnqueueTx(ctx, tx, id, mode, htmlID, failed, now)
		return err
	})
	if err != nil {
		return 0, err
	}
	return jobID, nil
}

func (s *Store) ImageHashes(ctx context.Context, html Artifact) (map[string]bool, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT url_hash FROM images WHERE article_id=? AND html_id=?`, html.ArticleID, html.ID)
	if err != nil {
		return nil, err
	}
	defer closeRows(rows)
	hashes := make(map[string]bool)
	for rows.Next() {
		var hash string
		if err := rows.Scan(&hash); err != nil {
			return nil, err
		}
		hashes[hash] = true
	}
	return hashes, rows.Err()
}
