package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jtprogru/afterlink/internal/archive"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

func (l *Library) Health(ctx context.Context) error {
	return l.checkBinding(ctx)
}

func copyStatus(html, md int64) string {
	if md != 0 {
		return "saved"
	}
	if html != 0 {
		return "html"
	}
	return "waiting"
}

const activeState = `CASE WHEN lease_until>clock_timestamp() THEN 'running' WHEN next_at>0 THEN 'retry_wait' ELSE 'queued' END`

// A source refusal on a manual copy doesn't clear a prior conversion error.
const lastTextFailure = `(SELECT failure FROM public.jobs WHERE article_id=a.id AND finished_at IS NOT NULL
	AND NOT images_only AND NOT cancelled AND NOT superseded
	AND (h.html_origin IS DISTINCT FROM 'manual' OR failure IS DISTINCT FROM 'unavailable')
	ORDER BY job_no DESC LIMIT 1)`

const jobFacts = `coalesce((SELECT CASE WHEN b.state='paused' AND (lease_until IS NULL OR lease_until<=clock_timestamp())
	THEN 'paused' ELSE ` + activeState + ` END FROM public.jobs LEFT JOIN public.batches b ON b.id=batch_id
	WHERE article_id=a.id AND finished_at IS NULL),''),
	coalesce(` + lastTextFailure + `,'')`

func (l *Library) readSnapshot(ctx context.Context, read func(pgx.Tx) error) error {
	if err := l.checkBinding(ctx); err != nil {
		return err
	}
	return pgx.BeginTxFunc(ctx, l.conn, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, read)
}

func (l *Library) Library(ctx context.Context) (store.Library, error) {
	var catalog store.Library
	err := l.readSnapshot(ctx, func(tx pgx.Tx) error {
		var err error
		catalog.Subscriptions, err = subscriptions(ctx, tx)
		if err != nil {
			return err
		}
		catalog.Articles, err = libraryRows(ctx, tx)
		return err
	})
	return catalog, err
}

func libraryRows(ctx context.Context, tx pgx.Tx) ([]store.LibraryRow, error) {
	rows, err := tx.Query(ctx, `SELECT a.id,a.seq,a.adapter,a.origin,a.url,`+articleSubscriptions+`,coalesce(o.imported_metadata,s.metadata,a.initial_metadata),o.title,o.author,a.unavailable_since IS NOT NULL,a.error IS NOT NULL,
		coalesce(s.html_id,0),coalesce(s.md_id,0),a.needs_check,s.md_id IS NOT NULL AND coalesce(h.html_origin='manual',false),`+jobFacts+`,`+missingCopy+`
		`+jobCandidates+`
		LEFT JOIN public.metadata_overrides o ON o.article_id=a.id AND o.snapshot_id=s.id ORDER BY a.seq DESC`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (store.LibraryRow, error) {
		var r store.LibraryRow
		var title, author *string
		var failure string
		var check bool
		err := row.Scan(&r.ID, &r.Seq, &r.Adapter, &r.Origin, &r.URL, &r.Subscriptions, &r.Metadata, &title, &author, &r.Unavailable, &r.HasError, &r.HTMLID, &r.MDID, &check, &r.Manual, &r.Active, &failure, &r.MissingCopy)
		if err != nil {
			return r, err
		}
		if title != nil {
			r.Title, r.Author = *title, *author
		}
		r.Status, r.HasError = copyStatus(r.HTMLID, r.MDID), r.HasError || failure != "" || r.Unavailable && !r.Manual
		if check {
			r.Status = "check"
		}
		return r, nil
	})
}

func articleTarget(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, id source.ArticleID) (store.ArticleCard, int64, error) {
	c := store.ArticleCard{ID: id}
	a := &c.Address
	var created time.Time
	var current int64
	var active, failure string
	var check bool
	err := q.QueryRow(ctx, `SELECT a.adapter,a.external_key,a.url,a.created_at,coalesce(a.current_snapshot_id,0),a.needs_check,`+jobFacts+`
		FROM public.articles a LEFT JOIN public.snapshots s ON s.id=a.current_snapshot_id
		LEFT JOIN public.artifacts h ON h.id=s.html_id AND h.kind='html' WHERE a.id=$1`, id).Scan(&a.Adapter, &a.ExternalKey, &a.URL, &created, &current, &check, &active, &failure)
	if errors.Is(err, pgx.ErrNoRows) {
		return store.ArticleCard{}, 0, store.ErrNotFound
	}
	if err != nil {
		return store.ArticleCard{}, 0, err
	}
	if resolved, err := source.Resolve(a.URL); err != nil || resolved != *a || a.ArticleID() != id {
		return store.ArticleCard{}, 0, store.ErrConflict
	}
	if check {
		c.Status = "check"
	}
	c.Busy = active != ""
	c.CreatedAt = created.UnixMilli()
	c.Error = downloadFailure(failure)
	return c, current, nil
}

func downloadFailure(code string) string {
	switch code {
	case "":
		return ""
	case "corrupt":
		return "Не удалось проверить сохранённый HTML"
	case "http", "unavailable":
		return "Не удалось загрузить статью с сайта"
	case "extract":
		return "Не удалось извлечь статью из HTML"
	case "convert":
		return "Не удалось преобразовать статью в Markdown"
	case "changed":
		return "Статья изменилась во время загрузки"
	default:
		return "Не удалось обработать статью"
	}
}

func (l *Library) ArticleTarget(ctx context.Context, id source.ArticleID) (source.Address, int64, bool, error) {
	if err := l.checkBinding(ctx); err != nil {
		return source.Address{}, 0, false, err
	}
	c, current, err := articleTarget(ctx, l.conn, id)
	return c.Address, current, c.Busy, err
}

func (l *Library) Card(ctx context.Context, id source.ArticleID) (store.ArticleCard, error) {
	var c store.ArticleCard
	err := l.readSnapshot(ctx, func(tx pgx.Tx) error {
		var current int64
		var err error
		c, current, err = articleTarget(ctx, tx, id)
		if err != nil {
			return err
		}
		var failure string
		var images, localHTML bool
		var problem *string
		if err := tx.QueryRow(ctx, `SELECT a.seq,`+missingCopy+`,a.origin,a.initial_metadata,coalesce(a.updated_at,0),a.checked_at,a.unavailable_since,coalesce(a.check_error,''),a.error,`+articleSubscriptions+`,
			CASE WHEN $2 THEN 0 ELSE `+retryID+` END,coalesce(failed.failure,''),coalesce(failed.legacy_error,''),coalesce(failed.images_only,false),coalesce(failed.local_html,false)
			`+jobCandidates+` WHERE a.id=$1`, id, c.Busy).Scan(&c.Seq, &c.MissingCopy, &c.Origin, &c.Meta, &c.UpdatedAt, &c.CheckedAt, &c.UnavailableSince, &c.CheckError, &problem, &c.Subscriptions, &c.RetryID, &failure, &c.RetryError, &images, &localHTML); err != nil {
			return err
		}
		if problem != nil {
			c.Error = *problem
		}
		if c.RetryID != 0 {
			if c.RetryError == "" {
				c.RetryError = downloadFailure(failure)
			}
			switch {
			case images:
				c.RetryStage = "images"
			case !localHTML:
				c.RetryStage = "download"
			case failure == "convert":
				c.RetryStage = "convert"
			default:
				c.RetryStage = "verify"
			}
		} else {
			c.RetryError = ""
		}
		if err := latestJob(ctx, tx, &c); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, snapshotQuery+` ORDER BY s.id DESC`, id)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			v, err := scanSnapshot(rows, id)
			if err != nil {
				return err
			}
			c.History = append(c.History, v.Snapshot)
			if v.ID == current {
				c.Current = v.current()
				c.Meta = c.Current.Meta
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if c.Current.ID != current {
			return store.ErrNotFound
		}
		if c.Status != "check" {
			c.Status = copyStatus(c.Current.HTML.ID, c.Current.MD.ID)
		}
		c.ManualPair = c.Current.MD.ID != 0 && c.Current.HTML.HTMLOrigin == "manual"
		return nil
	})
	return c, err
}

func latestJob(ctx context.Context, tx pgx.Tx, c *store.ArticleCard) error {
	j := &c.Latest
	var failure string
	err := tx.QueryRow(ctx, `SELECT job_no,coalesce(batch_id,0),attempts,next_at,`+jobDetails+`,
		`+jobState+`,`+jobOperation+`,finished_at IS NULL AND EXISTS (SELECT FROM public.batches b WHERE b.id=batch_id AND b.state='paused'),
		finished_at IS NULL AND html_origin='manual' AND legacy_operation IS NULL
		FROM public.jobs j WHERE article_id=$1 AND NOT superseded ORDER BY job_no DESC LIMIT 1`, c.ID).Scan(
		&j.ID, &j.BatchID, &j.Attempts, &j.NextAt, &j.Stage, &j.Error, &j.Warning, &j.UpdatedAt, &failure, &j.State, &j.Operation, &c.Paused, &j.ResumeUpload)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if j.Error == "" {
		j.Error = downloadFailure(failure)
	}
	j.SourceFailure = failure == "unavailable"
	return nil
}

const snapshotQuery = `SELECT s.id,s.created_at,s.metadata,o.title,o.author,o.imported_metadata,
	s.html_id,coalesce(h.kind,''),coalesce(h.object_key,''),coalesce(h.size,0),coalesce(h.sha256,''),coalesce(h.html_origin,''),
	coalesce(s.md_id,0),coalesce(m.kind,''),coalesce(m.object_key,''),coalesce(m.size,0),coalesce(m.sha256,'')
	FROM public.checked_snapshots s LEFT JOIN public.artifacts h ON h.id=s.verified_html_id
	LEFT JOIN public.artifacts m ON m.id=s.verified_md_id
	LEFT JOIN public.metadata_overrides o ON o.article_id=s.article_id AND o.snapshot_id=s.id
	WHERE s.article_id=$1`

type snapshotRow struct {
	store.Snapshot
	title, author *string
	imported      *source.Metadata
}

// Правка относится только к текущей проекции, а не к архивной версии с тем же номером.
func (v snapshotRow) current() store.Snapshot {
	if v.imported != nil {
		v.Meta = *v.imported
	}
	if v.title != nil {
		v.Meta.Title, v.Meta.Author = *v.title, *v.author
	}
	return v.Snapshot
}

func scanSnapshot(row pgx.Row, id source.ArticleID) (snapshotRow, error) {
	var v snapshotRow
	var created time.Time
	h, m := &v.HTML, &v.MD
	err := row.Scan(&v.ID, &created, &v.Meta, &v.title, &v.author, &v.imported,
		&h.ID, &h.Kind, &h.Key, &h.Size, &h.SHA256, &h.HTMLOrigin,
		&m.ID, &m.Kind, &m.Key, &m.Size, &m.SHA256)
	if errors.Is(err, pgx.ErrNoRows) {
		return snapshotRow{}, store.ErrNotFound
	}
	if err != nil {
		return snapshotRow{}, err
	}
	v.ArticleID, v.CreatedAt = id, created.UnixMilli()
	// Оставляем номера повреждённых файлов в истории: их чтение даст 409, не 404.
	h.ArticleID = id
	if h.Kind != "html" || h.Validate() != nil {
		*h = store.Artifact{ID: h.ID}
	}
	if m.ID != 0 {
		m.ArticleID = id
		if m.Kind != "md" || m.Validate() != nil {
			*m = store.Artifact{ID: m.ID}
		}
	}
	return v, nil
}

func (l *Library) Snapshot(ctx context.Context, id source.ArticleID, version int64) (store.Snapshot, error) {
	if err := l.checkBinding(ctx); err != nil {
		return store.Snapshot{}, err
	}
	v, err := scanSnapshot(l.conn.QueryRow(ctx, snapshotQuery+` AND s.id=coalesce(nullif($2::bigint,0),
		(SELECT current_snapshot_id FROM public.articles WHERE id=$1))`, id, version), id)
	if err != nil {
		return store.Snapshot{}, err
	}
	if version == 0 {
		return v.current(), nil
	}
	return v.Snapshot, nil
}

// Резерв задания и произвольный ключ бакета не дают права на чтение файла.
func (l *Library) registeredText(ctx context.Context, a store.Artifact) error {
	if a.ID <= 0 || a.Kind != "html" && a.Kind != "md" || a.Validate() != nil {
		return store.ErrInvalid
	}
	if err := l.checkBinding(ctx); err != nil {
		return err
	}
	var registered store.Artifact
	err := l.conn.QueryRow(ctx, `SELECT b.id,b.article_id,b.kind,b.object_key,b.size,b.sha256,coalesce(b.html_origin,'')
		FROM public.artifacts b JOIN public.checked_snapshots s ON s.article_id=b.article_id
		AND b.id=CASE b.kind WHEN 'html' THEN s.verified_html_id WHEN 'md' THEN s.verified_md_id END
		WHERE b.article_id=$1 AND b.id=$2`, a.ArticleID, a.ID).
		Scan(&registered.ID, &registered.ArticleID, &registered.Kind, &registered.Key, &registered.Size, &registered.SHA256, &registered.HTMLOrigin)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && a != registered {
		return store.ErrInvalid
	}
	return err
}

func (l *Library) ReadArtifact(ctx context.Context, a store.Artifact) ([]byte, error) {
	if err := l.registeredText(ctx, a); err != nil {
		return nil, err
	}
	return archive.ReadBlobVerified(ctx, l.objects, a)
}

func (l *Library) ImageHashes(ctx context.Context, h store.Artifact) (map[string]bool, error) {
	if h.Kind != "html" {
		return nil, store.ErrInvalid
	}
	if err := l.registeredText(ctx, h); err != nil {
		return nil, err
	}
	rows, err := l.conn.Query(ctx, `SELECT i.url_hash FROM public.checked_snapshots s
		JOIN public.jobs owner ON owner.operation_id=s.operation_id
		JOIN public.images i ON i.article_id=s.article_id AND i.operation_id=coalesce(owner.html_source,owner.operation_id)
		JOIN public.artifacts b ON b.article_id=s.article_id AND b.id=i.img_id AND b.kind='img'
		AND b.object_key=i.object_key AND b.size=i.size AND b.sha256=i.sha256
		WHERE s.article_id=$1 AND s.verified_html_id=$2`, h.ArticleID, h.ID)
	if err != nil {
		return nil, err
	}
	hashes := make(map[string]bool)
	var hash string
	_, err = pgx.ForEachRow(rows, []any{&hash}, func() error {
		hashes[hash] = true
		return nil
	})
	return hashes, err
}
