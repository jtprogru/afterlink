package postgres

import (
	"context"
	"crypto/rand"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jtprogru/afterlink/internal/archive"
	"github.com/jtprogru/afterlink/internal/article"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

// Job separates the stable publication ID from the current worker lease.
type Job = store.Publication

// PrepareManual reserves the expected content before PUT. On a storage failure
// the returned job still identifies the reservation, not a published snapshot.
func (l *Library) PrepareManual(ctx context.Context, id source.ArticleID, expected int64, raw []byte, seq ...int64) (Job, error) {
	if len(raw) == 0 || len(raw) > 20<<20 || expected < 0 {
		return Job{}, store.ErrInvalid
	}
	md, meta, err := l.convert(ctx, id, raw)
	if err != nil {
		return Job{}, err
	}
	h, err := archive.Describe(id, "html", "manual", raw)
	if err != nil {
		return Job{}, err
	}
	m, err := archive.Describe(id, "md", "", md)
	if err != nil {
		return Job{}, err
	}
	job := Job{Operation: rand.Text(), Token: rand.Text()}
	err = l.writeCard(ctx, id, seq, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `INSERT INTO public.jobs(operation_id,token,lease_until,article_id,expected_snapshot_id,
			html_key,html_size,html_sha256,md_key,md_size,md_sha256,metadata)
			SELECT $1,$2,clock_timestamp()+interval '5 minutes',id,current_snapshot_id,$5,$6,$7,$8,$9,$10,$11
			FROM public.articles WHERE id=$3 AND coalesce(current_snapshot_id,0)=$4
			ON CONFLICT (article_id) WHERE finished_at IS NULL DO NOTHING`, job.Operation, job.Token, id, expected, h.Key, h.Size, h.SHA256, m.Key, m.Size, m.SHA256, meta)
		if err == nil && tag.RowsAffected() != 1 {
			return store.ErrConflict
		}
		return err
	})
	if err != nil {
		return Job{}, err
	}
	if err := l.storeText(ctx, job, h, raw); err != nil {
		return job, err
	}
	return job, l.storeText(ctx, job, m, md)
}

func (l *Library) address(ctx context.Context, id source.ArticleID) (source.Address, error) {
	var a source.Address
	err := l.conn.QueryRow(ctx, `SELECT adapter,external_key,url FROM public.articles WHERE id=$1`, id).Scan(&a.Adapter, &a.ExternalKey, &a.URL)
	if err != nil {
		return source.Address{}, err
	}
	if resolved, err := source.Resolve(a.URL); err != nil || resolved != a || a.ArticleID() != id {
		return source.Address{}, store.ErrConflict
	}
	return a, nil
}

func (l *Library) convert(ctx context.Context, id source.ArticleID, raw []byte) ([]byte, source.Metadata, error) {
	a, err := l.address(ctx, id)
	if err != nil {
		return nil, source.Metadata{}, err
	}
	doc, err := source.Extract(ctx, a, raw)
	if err != nil {
		return nil, source.Metadata{}, err
	}
	md, err := article.MarkdownDocument(ctx, doc.Body, doc.Meta.Title, a.URL, doc.Meta.Complexity, doc.Meta.Labels)
	return md, doc.Meta, err
}

func (l *Library) storeObject(ctx context.Context, a store.Artifact, data []byte) error {
	if err := l.checkBinding(ctx); err != nil {
		return err
	}
	if l.deletion {
		return l.putReserved(ctx, a, data)
	}
	return putVerified(ctx, l.objects, a, data)
}

func putVerified(ctx context.Context, objects Objects, a store.Artifact, data []byte) error {
	putErr := objects.PutIfAbsent(ctx, a.Key, data)
	// The server may have committed even if the reply was lost.
	if _, err := archive.ReadBlobVerified(ctx, objects, a); err != nil {
		return errors.Join(putErr, err)
	}
	return nil
}

// Confirm each durable upload separately; an absent reservation is not a lost file.
func (l *Library) storeText(ctx context.Context, j Job, a store.Artifact, data []byte) error {
	if err := l.storeObject(ctx, a, data); err != nil {
		return err
	}
	return l.confirmText(ctx, j, a)
}

func (l *Library) confirmText(ctx context.Context, j Job, a store.Artifact) error {
	return l.write(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE public.jobs SET html_confirmed=html_confirmed OR $3='html',md_confirmed=md_confirmed OR $3='md'
			WHERE operation_id=$1 AND token=$2 AND lease_until>clock_timestamp() AND $4 IN (html_key,md_key)`, j.Operation, j.Token, a.Kind, a.Key)
		if err == nil && tag.RowsAffected() != 1 {
			return store.ErrLease
		}
		if err == nil && a.Kind == "html" && a.HTMLOrigin == "auto" {
			// Новая загрузка подтверждает доступность оригинала, локальная пересборка — нет.
			_, err = tx.Exec(ctx, `UPDATE public.articles a SET checked_at=floor(extract(epoch FROM clock_timestamp())*1000)::bigint,
				check_error=NULL,unavailable_since=NULL FROM public.jobs j WHERE j.operation_id=$1 AND j.article_id=a.id
				AND j.expected_snapshot_id IS NOT DISTINCT FROM a.current_snapshot_id`, j.Operation)
		}
		return err
	})
}

// Reclaim takes over an interrupted publication, retaining the previous object keys.
func (l *Library) Reclaim(ctx context.Context, operation string) (Job, error) {
	return l.reclaim(ctx, operation, "", nil)
}

func (l *Library) reclaim(ctx context.Context, operation string, id source.ArticleID, seq []int64) (Job, error) {
	j := Job{Operation: operation, Token: rand.Text()}
	err := l.writeCard(ctx, id, seq, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE public.jobs SET token=$2,lease_until=clock_timestamp()+interval '5 minutes'
			WHERE operation_id=$1 AND finished_at IS NULL AND lease_until<=clock_timestamp()
			AND (batch_id IS NULL OR EXISTS (SELECT FROM public.batches b WHERE b.id=batch_id AND b.state='active'))`, operation, j.Token)
		if err == nil && tag.RowsAffected() != 1 {
			return store.ErrLease
		}
		return err
	})
	if err != nil {
		return Job{}, err
	}
	return j, nil
}

type reservation struct {
	id                                               source.ArticleID
	snapshot, expected, checkpoint                   int64
	html, md                                         store.Artifact
	htmlConfirmed, imagesOnly, rebuild, importedHTML bool
	htmlSource                                       string
}

func (l *Library) reservation(ctx context.Context, j Job) (reservation, error) {
	if err := l.checkBinding(ctx); err != nil {
		return reservation{}, err
	}
	var r reservation
	var owner bool
	err := l.conn.QueryRow(ctx, `SELECT j.article_id,coalesce(s.id,0),coalesce(j.expected_snapshot_id,0),
		coalesce(j.token=$2 AND j.lease_until>clock_timestamp(),false),
		h.html_confirmed,j.images_only,j.rebuild,h.legacy_html,h.html_origin,coalesce(h.checkpoint_id,0),coalesce(h.html_key,''),coalesce(h.html_size,0),coalesce(h.html_sha256,''),coalesce(j.html_source,''),
		coalesce(j.md_key,''),coalesce(j.md_size,0),coalesce(j.md_sha256,'')
		FROM public.jobs j JOIN public.jobs h ON h.operation_id=coalesce(j.html_source,j.operation_id)
		LEFT JOIN public.snapshots s ON s.operation_id=j.operation_id AND s.md_id IS NOT NULL
		WHERE j.operation_id=$1`, j.Operation, j.Token).
		Scan(&r.id, &r.snapshot, &r.expected, &owner, &r.htmlConfirmed, &r.imagesOnly, &r.rebuild, &r.importedHTML, &r.html.HTMLOrigin, &r.checkpoint, &r.html.Key, &r.html.Size, &r.html.SHA256, &r.htmlSource, &r.md.Key, &r.md.Size, &r.md.SHA256)
	if err != nil {
		return reservation{}, err
	}
	if !owner && r.snapshot == 0 {
		return reservation{}, store.ErrLease
	}
	if r.htmlSource != "" && (!r.htmlConfirmed || r.html.Key == "" || !r.rebuild && r.checkpoint != 0 && r.checkpoint != r.expected) {
		return reservation{}, store.ErrConflict
	}
	r.html.ArticleID, r.html.Kind = r.id, "html"
	r.md.ArticleID, r.md.Kind = r.id, "md"
	return r, nil
}

// RetryManual accepts only the same file. With nil input, recover from the durable HTML.
func (l *Library) RetryManual(ctx context.Context, j Job, raw []byte) error {
	r, err := l.reservation(ctx, j)
	if err != nil {
		return err
	}
	if r.snapshot != 0 || r.rebuild || r.html.HTMLOrigin != "manual" {
		return store.ErrConflict
	}
	if raw == nil {
		raw, err = archive.ReadBlobVerified(ctx, l.objects, r.html)
		if err != nil {
			return err
		}
	} else {
		if !archive.Matches(r.html, raw) {
			return store.ErrConflict
		}
		if err := l.storeText(ctx, j, r.html, raw); err != nil {
			return err
		}
	}
	md, _, err := l.convert(ctx, r.id, raw)
	if err != nil {
		return err
	}
	if !archive.Matches(r.md, md) {
		return store.ErrConflict
	}
	return l.storeText(ctx, j, r.md, md)
}

func insertArtifact(ctx context.Context, tx pgx.Tx, a *store.Artifact) error {
	return tx.QueryRow(ctx, `INSERT INTO public.artifacts(article_id,kind,object_key,size,sha256,html_origin)
		VALUES($1,$2,$3,$4,$5,nullif($6,'')) RETURNING id`, a.ArticleID, a.Kind, a.Key, a.Size, a.SHA256, a.HTMLOrigin).Scan(&a.ID)
}

// Publish verifies both objects outside the transaction and commits all visible effects together.
func (l *Library) Publish(ctx context.Context, j Job) (int64, error) {
	r, err := l.reservation(ctx, j)
	if err != nil || r.snapshot != 0 {
		return r.snapshot, err
	}
	if r.imagesOnly {
		return 0, store.ErrConflict
	}
	id, expected, h, m := r.id, r.expected, r.html, r.md
	var snapshot int64
	for _, a := range []store.Artifact{h, m} {
		if _, err := archive.ReadBlobVerified(ctx, l.objects, a); err != nil {
			return 0, err
		}
	}
	err = l.write(ctx, func(tx pgx.Tx) error {
		// A second delivery may have won while we were checking the objects.
		err := tx.QueryRow(ctx, `SELECT id FROM public.snapshots WHERE operation_id=$1 AND md_id IS NOT NULL`, j.Operation).Scan(&snapshot)
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if r.rebuild {
			err = tx.QueryRow(ctx, `SELECT s.html_id FROM public.snapshots s JOIN public.artifacts a ON a.id=s.html_id
				WHERE s.id=$1 AND s.article_id=$2 AND a.kind='html' AND a.object_key=$3 AND a.size=$4 AND a.sha256=$5 AND a.html_origin=$6`,
				expected, id, h.Key, h.Size, h.SHA256, h.HTMLOrigin).Scan(&h.ID)
		} else if r.checkpoint != 0 {
			owner := r.htmlSource
			if owner == "" {
				owner = j.Operation
			}
			err = tx.QueryRow(ctx, `SELECT s.html_id FROM public.snapshots s JOIN public.artifacts a ON a.id=s.html_id
				WHERE s.id=$1 AND s.operation_id=$2 AND a.object_key=$3 AND a.size=$4 AND a.sha256=$5`, r.checkpoint, owner, h.Key, h.Size, h.SHA256).Scan(&h.ID)
		} else if r.importedHTML {
			// SQLite регистрирует HTML ещё до публикации первой пары.
			err = tx.QueryRow(ctx, `SELECT id FROM public.artifacts WHERE article_id=$1 AND kind='html' AND object_key=$2 AND size=$3 AND sha256=$4 AND html_origin=$5`, id, h.Key, h.Size, h.SHA256, h.HTMLOrigin).Scan(&h.ID)
		} else {
			err = insertArtifact(ctx, tx, &h)
		}
		if err != nil {
			return err
		}
		if err = insertArtifact(ctx, tx, &m); err != nil {
			return err
		}
		err = tx.QueryRow(ctx, `INSERT INTO public.snapshots(article_id,operation_id,html_id,md_id,metadata)
			SELECT j.article_id,j.operation_id,$2,$3,h.metadata FROM public.jobs j
			JOIN public.jobs h ON h.operation_id=coalesce(j.html_source,j.operation_id) WHERE j.operation_id=$1 RETURNING id`, j.Operation, h.ID, m.ID).Scan(&snapshot)
		if err != nil {
			return err
		}
		if r.rebuild {
			_, err = tx.Exec(ctx, `INSERT INTO public.metadata_overrides(article_id,snapshot_id,title,author,imported_metadata)
				SELECT article_id,$3,title,author,imported_metadata FROM public.metadata_overrides WHERE article_id=$1 AND snapshot_id=$2`, id, expected, snapshot)
			if err != nil {
				return err
			}
		}
		tag, err := tx.Exec(ctx, `WITH updated AS (
			UPDATE public.articles SET current_snapshot_id=$2,revision=revision+1,needs_check=false,error=NULL,updated_at=floor(extract(epoch FROM clock_timestamp())*1000)::bigint
			WHERE id=$1 AND coalesce(current_snapshot_id,0)=$3 RETURNING id,revision,current_snapshot_id)
			INSERT INTO public.outbox(article_id,revision,snapshot_id) SELECT * FROM updated`, id, snapshot, expected)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return store.ErrConflict
		}
		tag, err = tx.Exec(ctx, `UPDATE public.jobs SET finished_at=clock_timestamp(),token=NULL,lease_until=NULL,html_confirmed=(html_key IS NOT NULL),md_confirmed=true
			WHERE operation_id=$1 AND token=$2 AND lease_until>clock_timestamp()`, j.Operation, j.Token)
		if err == nil && tag.RowsAffected() != 1 {
			return store.ErrLease
		}
		return err
	})
	if err != nil {
		return 0, err
	}
	return snapshot, nil
}
