package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/jtprogru/afterlink/internal/source"
)

func checkVersion(ctx context.Context, tx *sql.Tx, j Job) error {
	var ok bool
	err := tx.QueryRowContext(ctx, `SELECT coalesce(a.current_snapshot_id,0)=? AND coalesce(j.html_id,0)=?
		AND (j.operation!='images' OR j.html_id IS v.html_id)
		FROM jobs j JOIN articles a ON a.id=j.article_id LEFT JOIN snapshots v ON v.id=a.current_snapshot_id WHERE j.id=?`, j.SnapshotID, j.HTMLID, j.ID).Scan(&ok)
	if err != nil {
		return err
	}
	if !ok {
		return ErrConflict
	}
	return nil
}

// Checkpoint makes only the first HTML visible. Later downloads belong to the job until Publish.
func (s *Store) Checkpoint(ctx context.Context, j *Job, html Artifact, meta source.Metadata, now func() time.Time) error {
	pending := *j
	err := s.writeJob(ctx, pending, now, func(tx *sql.Tx, ms int64) error {
		if err := checkVersion(ctx, tx, pending); err != nil {
			return err
		}
		if j.Operation == "images" || html.ArticleID != j.ArticleID || html.Kind != "html" || html.ID != j.HTMLID {
			return ErrInvalid
		}
		if html.ID == 0 {
			if html.HTMLOrigin != "auto" || j.Operation != "process" && j.Operation != "refresh" {
				return ErrInvalid
			}
			id, err := InsertArtifact(ctx, tx, html)
			if err != nil {
				return err
			}
			pending.HTMLID = id
		} else {
			stored, err := ArtifactByID(ctx, tx, j.ArticleID, j.HTMLID)
			if err != nil {
				return err
			}
			if html != stored {
				return ErrConflict
			}
		}
		_, err := tx.ExecContext(ctx, `UPDATE jobs SET html_id=?,stage='convert',updated_at=?,redirect_url=NULL,redirect_hops=0 WHERE id=?`, pending.HTMLID, ms, j.ID)
		if err != nil {
			return err
		}
		if j.SnapshotID == 0 {
			pending.SnapshotID, err = saveSnapshot(ctx, tx, pending, 0, meta, ms)
		}
		return err
	})
	if err == nil {
		j.HTMLID, j.SnapshotID, j.Stage = pending.HTMLID, pending.SnapshotID, "convert"
	}
	return err
}

func (s *Store) Publish(ctx context.Context, j Job, md Artifact, meta source.Metadata, warning string, now func() time.Time) error {
	_, err := s.PublishSnapshot(ctx, j, md, meta, warning, now)
	return err
}

// PublishSnapshot возвращает номер готовой пары только после фиксации задания.
func (s *Store) PublishSnapshot(ctx context.Context, j Job, md Artifact, meta source.Metadata, warning string, now func() time.Time) (int64, error) {
	var snapshotID int64
	err := s.writeJob(ctx, j, now, func(tx *sql.Tx, ms int64) error {
		if err := checkVersion(ctx, tx, j); err != nil {
			return err
		}
		if j.SnapshotID == 0 {
			return ErrConflict
		}
		if j.Operation == "images" || j.HTMLID == 0 || md.ArticleID != j.ArticleID || md.ID != 0 || md.Kind != "md" {
			return ErrInvalid
		}
		mdID, err := InsertArtifact(ctx, tx, md)
		if err != nil {
			return err
		}
		if snapshotID, err = saveSnapshot(ctx, tx, j, mdID, meta, ms); err != nil {
			return err
		}
		return finishJob(ctx, tx, j, ms, "", false, warning)
	})
	if err != nil {
		return 0, err
	}
	return snapshotID, nil
}

func saveSnapshot(ctx context.Context, tx *sql.Tx, j Job, mdID int64, meta source.Metadata, ms int64) (int64, error) {
	for _, date := range []string{meta.PublishedAt, meta.ModifiedAt} {
		if date != "" {
			if _, err := time.Parse(time.RFC3339, date); err != nil {
				return 0, ErrInvalid
			}
		}
	}
	if meta.Hubs == nil {
		meta.Hubs = []string{}
	}
	if meta.Labels == nil {
		meta.Labels = []string{}
	}
	raw, err := json.Marshal(meta)
	if err != nil {
		return 0, err
	}
	var snapshotID int64
	err = tx.QueryRowContext(ctx, `INSERT INTO snapshots(article_id,html_id,md_id,created_at,job_id,metadata)
		VALUES(?,?,nullif(?,0),?,?,?) RETURNING id`, j.ArticleID, j.HTMLID, mdID, ms, j.ID, string(raw)).Scan(&snapshotID)
	if err != nil {
		return 0, err
	}
	// Descriptive fields have a fallback; labels, complexity and modification date belong to this edition only.
	replace := mdID != 0 && (j.Operation == "refresh" || j.Operation == "browser")
	_, err = tx.ExecContext(ctx, `UPDATE articles SET current_snapshot_id=v.id,updated_at=v.created_at,
		status=CASE WHEN v.md_id IS NULL THEN 'html' ELSE 'saved' END,
		error=CASE WHEN v.md_id IS NULL THEN error END,
		title=CASE WHEN title='' OR (? AND ?!='') THEN ? ELSE title END,
		author=CASE WHEN author='' OR (? AND ?!='') THEN ? ELSE author END,
		published_at=CASE WHEN coalesce(published_at,'')='' OR (? AND ?!='') THEN nullif(?,'') ELSE published_at END,
		hubs=CASE WHEN json_array_length(hubs)=0 OR (? AND json_array_length(v.metadata,'$.Hubs')>0)
			THEN json_extract(v.metadata,'$.Hubs') ELSE hubs END,
		labels=json_extract(v.metadata,'$.Labels'),complexity=?,modified_at=nullif(?,'')
		FROM snapshots v WHERE v.id=? AND articles.id=v.article_id`, replace, meta.Title, meta.Title, replace, meta.Author, meta.Author,
		replace, meta.PublishedAt, meta.PublishedAt, replace, meta.Complexity, meta.ModifiedAt, snapshotID)
	return snapshotID, err
}

func JobImage(ctx context.Context, q Queryer, j Job, hash string) (Artifact, string, error) {
	var id int64
	var mime string
	err := q.QueryRowContext(ctx, `SELECT img_id,mime FROM images WHERE article_id=? AND html_id=? AND url_hash=?`, j.ArticleID, j.HTMLID, hash).Scan(&id, &mime)
	if errors.Is(err, sql.ErrNoRows) {
		return Artifact{}, "", ErrNotFound
	}
	if err != nil {
		return Artifact{}, "", err
	}
	img, err := ArtifactByID(ctx, q, j.ArticleID, id)
	if err != nil {
		return Artifact{}, "", err
	}
	if img.Kind != "img" {
		return Artifact{}, "", ErrInvalid
	}
	return img, mime, nil
}

func (s *Store) BindImage(ctx context.Context, j Job, hash string, img Artifact, mime string, now func() time.Time) error {
	return s.writeJob(ctx, j, now, func(tx *sql.Tx, ms int64) error {
		if err := checkVersion(ctx, tx, j); err != nil {
			return err
		}
		if j.HTMLID == 0 || j.Operation == "rebuild" || img.ID != 0 || img.ArticleID != j.ArticleID || img.Kind != "img" || !artifactDigest.MatchString(hash) {
			return ErrInvalid
		}
		id, err := InsertArtifact(ctx, tx, img)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO images(article_id,html_id,url_hash,img_id,mime) VALUES(?,?,?,?,?)
			ON CONFLICT(article_id,html_id,url_hash) DO UPDATE SET img_id=excluded.img_id,mime=excluded.mime`, j.ArticleID, j.HTMLID, hash, id, mime)
		return err
	})
}

func (s *Store) FinishImages(ctx context.Context, j Job, warning string, now func() time.Time) error {
	return s.writeJob(ctx, j, now, func(tx *sql.Tx, ms int64) error {
		if err := checkVersion(ctx, tx, j); err != nil {
			return err
		}
		if j.Operation != "images" || j.HTMLID == 0 {
			return ErrInvalid
		}
		return finishJob(ctx, tx, j, ms, "", false, warning)
	})
}
