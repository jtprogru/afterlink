package postgres

import (
	"context"
	"crypto/rand"
	"errors"
	"io/fs"

	"github.com/jackc/pgx/v5"
	"github.com/jtprogru/afterlink/internal/archive"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

// StartDownload is explicit. Adding the link never creates this job.
func (l *Library) StartDownload(ctx context.Context, id source.ArticleID, expected int64) (Job, error) {
	return l.createDownload(ctx, id, expected, false, rand.Text())
}

func (l *Library) downloadReservation(ctx context.Context, j Job) (reservation, error) {
	r, err := l.reservation(ctx, j)
	if err != nil {
		return reservation{}, err
	}
	if r.snapshot != 0 || r.imagesOnly || !r.rebuild && !r.importedHTML && r.html.HTMLOrigin != "auto" {
		return reservation{}, store.ErrConflict
	}
	return r, nil
}

// DownloadSource returns nil HTML only when a GET is needed. A missing published
// checkpoint or an unreadable bucket is not permission to refetch the page.
func (l *Library) DownloadSource(ctx context.Context, j Job) (source.Address, []byte, error) {
	r, err := l.downloadReservation(ctx, j)
	if err != nil {
		return source.Address{}, nil, err
	}
	a, err := l.address(ctx, r.id)
	if err != nil || r.html.Key == "" {
		return a, nil, err
	}
	raw, err := archive.ReadBlobVerified(ctx, l.objects, r.html)
	if !r.htmlConfirmed && r.checkpoint == 0 && r.md.Key == "" && errors.Is(err, fs.ErrNotExist) {
		return a, nil, nil
	}
	return a, raw, err
}

// Persist the digest and key before PUT. A retry never changes the reservation.
func (l *Library) stage(ctx context.Context, j Job, a store.Artifact, data []byte, meta source.Metadata, incomplete bool) (store.Artifact, error) {
	reserved := a.Key != ""
	if reserved && !archive.Matches(a, data) {
		return a, store.ErrConflict
	}
	if !reserved {
		var err error
		a, err = archive.Describe(a.ArticleID, a.Kind, a.HTMLOrigin, data)
		if err != nil {
			return a, err
		}
	}
	if !reserved || a.Kind == "md" {
		err := l.write(ctx, func(tx pgx.Tx) error {
			sql := `UPDATE public.jobs SET md_key=$3,md_size=$4,md_sha256=$5,images_incomplete=$6 WHERE md_key IS NULL AND (html_key IS NOT NULL OR html_source IS NOT NULL)`
			args := []any{j.Operation, j.Token, a.Key, a.Size, a.SHA256}
			if a.Kind == "html" {
				sql = `UPDATE public.jobs SET html_key=$3,html_size=$4,html_sha256=$5,metadata=$6 WHERE html_key IS NULL`
				args = append(args, meta)
			} else {
				if reserved {
					sql = `UPDATE public.jobs SET images_incomplete=$6 WHERE md_key=$3 AND md_size=$4 AND md_sha256=$5`
				}
				args = append(args, incomplete)
			}
			tag, err := tx.Exec(ctx, sql+` AND operation_id=$1 AND token=$2 AND lease_until>clock_timestamp() AND (html_origin='auto' OR legacy_operation='browser')`, args...)
			if err == nil && tag.RowsAffected() != 1 {
				return store.ErrLease
			}
			return err
		})
		if err != nil {
			return a, err
		}
	}
	if reserved {
		if _, err := archive.ReadBlobVerified(ctx, l.objects, a); err == nil {
			return a, l.confirmText(ctx, j, a)
		} else if !errors.Is(err, fs.ErrNotExist) {
			return a, err
		}
	}
	return a, l.storeText(ctx, j, a, data)
}

// An older PUT can still arrive. Keep its descriptor in the retired job and
// transfer the spent attempts, but not its key or lease, to the new operation.
func (l *Library) replaceLostHTML(ctx context.Context, j Job, r reservation, raw []byte, meta source.Metadata) (Job, store.Artifact, error) {
	if r.htmlConfirmed || r.checkpoint != 0 || r.md.Key != "" {
		return j, r.html, store.ErrConflict
	}
	if _, err := archive.ReadBlobVerified(ctx, l.objects, r.html); !errors.Is(err, fs.ErrNotExist) {
		if err == nil {
			err = store.ErrConflict
		}
		return j, r.html, err
	}
	h, err := archive.Describe(r.id, "html", "auto", raw)
	if err != nil {
		return j, r.html, err
	}
	next := Job{Operation: rand.Text(), Token: rand.Text()}
	err = l.write(ctx, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `WITH retired AS (
    UPDATE public.jobs j SET token=NULL,lease_until=NULL,finished_at=clock_timestamp(),failure='changed',superseded=true
    FROM public.articles a WHERE a.id=j.article_id AND a.current_snapshot_id IS NOT DISTINCT FROM j.expected_snapshot_id
    AND j.operation_id=$1 AND j.token=$2 AND j.lease_until>clock_timestamp() AND j.html_key=$3
    AND NOT j.html_confirmed AND j.md_key IS NULL AND j.checkpoint_id IS NULL
    RETURNING j.article_id,j.expected_snapshot_id,j.attempts,j.batch_id,j.retry_of)
   INSERT INTO public.jobs(article_id,expected_snapshot_id,attempts,batch_id,retry_of,operation_id,token,lease_until,html_origin,html_key,html_size,html_sha256,metadata)
   SELECT article_id,expected_snapshot_id,attempts,batch_id,retry_of,$4,$5,clock_timestamp()+interval '5 minutes','auto',$6,$7,$8,$9 FROM retired
   RETURNING job_no,coalesce(batch_id,0)`,
			j.Operation, j.Token, r.html.Key, next.Operation, next.Token, h.Key, h.Size, h.SHA256, meta).Scan(&next.JobID, &next.BatchID)
		if errors.Is(err, pgx.ErrNoRows) {
			return store.ErrLease
		}
		return err
	})
	if err != nil {
		return j, r.html, err
	}
	return next, h, l.storeText(ctx, next, h, raw)
}

// CheckpointHTML returns the operation owning these bytes. Only the very first
// HTML becomes visible before its matching Markdown is ready.
func (l *Library) CheckpointHTML(ctx context.Context, j Job, raw []byte, meta source.Metadata) (Job, error) {
	r, err := l.downloadReservation(ctx, j)
	if err != nil {
		return j, err
	}
	if r.htmlSource != "" || r.importedHTML {
		if !archive.Matches(r.html, raw) {
			return j, store.ErrConflict
		}
		return j, nil
	}
	var h store.Artifact
	if r.html.Key != "" && !archive.Matches(r.html, raw) {
		j, h, err = l.replaceLostHTML(ctx, j, r, raw, meta)
	} else {
		h, err = l.stage(ctx, j, r.html, raw, meta, false)
	}
	if err != nil || r.expected != 0 {
		return j, err
	}
	return j, l.write(ctx, func(tx pgx.Tx) error {
		if err := insertArtifact(ctx, tx, &h); err != nil {
			return err
		}
		var version int64
		if err := tx.QueryRow(ctx, `INSERT INTO public.snapshots(article_id,operation_id,html_id,metadata)
   SELECT article_id,operation_id,$2,metadata FROM public.jobs WHERE operation_id=$1 RETURNING id`, j.Operation, h.ID).Scan(&version); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `UPDATE public.articles SET current_snapshot_id=$2 WHERE id=$1 AND current_snapshot_id IS NULL`, r.id, version)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return store.ErrConflict
		}
		tag, err = tx.Exec(ctx, `UPDATE public.jobs SET checkpoint_id=$3,expected_snapshot_id=$3,html_confirmed=true
   WHERE operation_id=$1 AND token=$2 AND lease_until>clock_timestamp() AND expected_snapshot_id IS NULL`, j.Operation, j.Token, version)
		if err == nil && tag.RowsAffected() != 1 {
			return store.ErrLease
		}
		return err
	})
}

func (l *Library) StageMarkdown(ctx context.Context, j Job, md []byte, incomplete bool) error {
	r, err := l.downloadReservation(ctx, j)
	if err != nil {
		return err
	}
	if r.html.Key == "" || r.expected == 0 && (!r.importedHTML || r.html.HTMLOrigin != "manual") {
		return store.ErrConflict
	}
	_, err = l.stage(ctx, j, r.md, md, source.Metadata{}, incomplete)
	return err
}

// Меняем проверку оригинала в той же транзакции, что и исход допущенной попытки.
func recordPageFailure(ctx context.Context, tx pgx.Tx, j Job, check *store.PageCheck) error {
	tag, err := tx.Exec(ctx, `UPDATE public.articles a SET checked_at=ms,check_error=$2,
		unavailable_since=CASE WHEN $3 THEN coalesce(a.unavailable_since,ms) ELSE a.unavailable_since END
		FROM public.jobs j, (SELECT floor(extract(epoch FROM statement_timestamp())*1000)::bigint AS ms) t
		WHERE j.operation_id=$1 AND j.article_id=a.id AND j.expected_snapshot_id IS NOT DISTINCT FROM a.current_snapshot_id
		AND NOT j.images_only AND NOT j.rebuild AND j.html_source IS NULL AND j.html_origin='auto' AND NOT j.html_confirmed`,
		j.Operation, check.Message, check.Unavailable)
	if err == nil && tag.RowsAffected() != 1 {
		return store.ErrConflict
	}
	return err
}

func (l *Library) FailDownload(ctx context.Context, j Job, reason string, check *store.PageCheck) error {
	return l.write(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE public.jobs SET finished_at=clock_timestamp(),failure=$3,token=NULL,lease_until=NULL,redirect_url='',redirect_hops=0
   WHERE operation_id=$1 AND token=$2 AND lease_until>clock_timestamp() AND (html_origin='auto' OR legacy_operation='browser')`, j.Operation, j.Token, reason)
		if err == nil && tag.RowsAffected() != 1 {
			return store.ErrLease
		}
		if err == nil && check != nil {
			err = recordPageFailure(ctx, tx, j, check)
		}
		if err != nil {
			return err
		}
		// Новая ошибка текста заменяет старую из SQLite, но отказ сайта не портит ручную пару.
		_, err = tx.Exec(ctx, `UPDATE public.articles a SET error=NULL FROM public.jobs j
			WHERE j.operation_id=$1 AND j.article_id=a.id AND NOT j.images_only AND a.error IS NOT NULL
			AND j.expected_snapshot_id IS NOT DISTINCT FROM a.current_snapshot_id
			AND NOT (j.failure='unavailable' AND EXISTS (SELECT FROM public.snapshots s JOIN public.artifacts h ON h.id=s.html_id
				WHERE s.id=a.current_snapshot_id AND s.md_id IS NOT NULL AND h.html_origin='manual'))`, j.Operation)
		if err == nil && reason == "corrupt" {
			// A failed refresh can own unpublished HTML. Don't mark the previous copy.
			_, err = tx.Exec(ctx, `UPDATE public.articles a SET needs_check=true FROM public.jobs j
				JOIN public.snapshots s ON s.id=j.expected_snapshot_id
				WHERE j.operation_id=$1 AND j.article_id=a.id AND a.current_snapshot_id=s.id
				AND (j.images_only OR j.rebuild OR s.operation_id=coalesce(j.html_source,j.operation_id))`, j.Operation)
		}
		return err
	})
}
