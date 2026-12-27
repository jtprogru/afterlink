package postgres

import (
	"context"
	"crypto/rand"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jtprogru/afterlink/internal/logging"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

// EnqueueDownload records intent only. No lease or HTTP slot until the worker runs.
func (l *Library) EnqueueDownload(ctx context.Context, id source.ArticleID, expected int64) (string, error) {
	j, err := l.createDownload(ctx, id, expected, false, "")
	return j.Operation, err
}

func (l *Library) EnqueueImages(ctx context.Context, id source.ArticleID, expected int64) (string, error) {
	j, err := l.createDownload(ctx, id, expected, true, "")
	return j.Operation, err
}

func (l *Library) createDownload(ctx context.Context, id source.ArticleID, expected int64, images bool, token string) (Job, error) {
	j := Job{Operation: rand.Text(), Token: token}
	err := l.write(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `INSERT INTO public.jobs(operation_id,token,lease_until,article_id,expected_snapshot_id,html_origin,images_only)
   SELECT $1,nullif($2::text,''),CASE WHEN $2<>'' THEN clock_timestamp()+interval '5 minutes' END,id,current_snapshot_id,'auto',$5
   FROM public.articles WHERE id=$3 AND coalesce(current_snapshot_id,0)=$4 AND (NOT $5 OR current_snapshot_id IS NOT NULL)
   ON CONFLICT (article_id) WHERE finished_at IS NULL DO NOTHING`, j.Operation, j.Token, id, expected, images)
		if err == nil && tag.RowsAffected() != 1 {
			return store.ErrConflict
		}
		return err
	})
	if err != nil {
		return Job{}, err
	}
	return j, nil
}

// ClaimWork uses the same millisecond clock as the HTTP limits. Ownership, unlike
// the publisher's deadline, always expires by PostgreSQL time.
func (l *Library) ClaimWork(ctx context.Context, now int64) (store.Work, bool, error) {
	var w store.Work
	var stopped, obsolete int64
	err := l.write(ctx, func(tx pgx.Tx) error {
		// A stopped batch may still have had a live owner when the user stopped it.
		tag, err := tx.Exec(ctx, `UPDATE public.jobs j SET `+cancelJob+` FROM public.batches b
			WHERE j.batch_id=b.id AND b.state='stopped' AND j.finished_at IS NULL
			AND (j.lease_until IS NULL OR j.lease_until<=clock_timestamp())`)
		if err != nil {
			return err
		}
		stopped = tag.RowsAffected()
		// An obsolete request must not block a new job on the same article forever.
		tag, err = tx.Exec(ctx, `UPDATE public.jobs j SET `+clearLegacyProgress+`,finished_at=clock_timestamp(),failure='changed',token=NULL,lease_until=NULL,
    next_at=0,redirect_url='',redirect_hops=0 FROM public.articles a
    WHERE j.article_id=a.id AND (j.html_origin='auto' OR j.legacy_operation='browser') AND j.finished_at IS NULL
    AND (j.lease_until IS NULL OR j.lease_until<=clock_timestamp()) AND j.expected_snapshot_id IS DISTINCT FROM a.current_snapshot_id`)
		if err != nil {
			return err
		}
		obsolete = tag.RowsAffected()
		err = tx.QueryRow(ctx, `WITH due AS (
    SELECT j.operation_id FROM public.jobs j JOIN public.articles a ON a.id=j.article_id
    LEFT JOIN public.http_limits h ON h.key=a.adapter
    WHERE (j.html_origin='auto' OR j.legacy_operation='browser') AND j.finished_at IS NULL AND j.next_at<=$1
    AND (j.lease_until IS NULL OR j.lease_until<=clock_timestamp())
    AND j.expected_snapshot_id IS NOT DISTINCT FROM a.current_snapshot_id
    AND (j.batch_id IS NULL OR EXISTS (SELECT FROM public.batches b WHERE b.id=j.batch_id AND b.state='active'))
    AND (j.html_key IS NOT NULL OR j.html_source IS NOT NULL OR coalesce(h.until,0)<=$1)
    ORDER BY j.job_no LIMIT 1)
   UPDATE public.jobs j SET `+clearLegacyProgress+`,token=$2,lease_until=clock_timestamp()+interval '5 minutes',next_at=0
   FROM due WHERE j.operation_id=due.operation_id
   RETURNING j.operation_id,j.token,j.job_no,coalesce(j.batch_id,0),j.images_only,j.rebuild OR j.html_origin='manual' OR EXISTS
     (SELECT FROM public.jobs owner WHERE owner.operation_id=j.html_source AND owner.html_origin='manual'),
     j.attempts,j.redirect_url,j.redirect_hops`, now, rand.Text()).Scan(
			&w.Operation, &w.Token, &w.JobID, &w.BatchID, &w.ImagesOnly, &w.LocalOnly, &w.Attempts, &w.RedirectURL, &w.RedirectHops)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	})
	if err != nil {
		return store.Work{}, false, err
	}
	if stopped+obsolete > 0 {
		logging.From(ctx).InfoContext(ctx, "Отменены задания очереди", "component", "queue", "event", "queue.cancelled", "stopped", stopped, "obsolete", obsolete)
	}
	return w, w.Operation != "", nil
}

// DeferDownload освобождает аренду и сообщает, отменила ли остановка партии повтор.
func (l *Library) DeferDownload(ctx context.Context, j Job, until int64, redirect string, hops int, check *store.PageCheck) (cancelled bool, err error) {
	if until <= 0 || hops < 0 || hops > 3 || (redirect == "") != (hops == 0) {
		return false, store.ErrInvalid
	}
	var target source.Address
	if redirect != "" {
		a, err := source.Resolve(redirect)
		if err != nil || a.URL != redirect {
			return false, store.ErrInvalid
		}
		target = a
	}
	err = l.write(ctx, func(tx pgx.Tx) error {
		var id source.ArticleID
		var original string
		err := tx.QueryRow(ctx, `UPDATE public.jobs j SET next_at=$3,redirect_url=$4,redirect_hops=$5,token=NULL,lease_until=NULL
   FROM public.articles a WHERE j.article_id=a.id AND j.expected_snapshot_id IS NOT DISTINCT FROM a.current_snapshot_id
   AND j.operation_id=$1 AND j.token=$2 AND j.lease_until>clock_timestamp() AND j.html_origin='auto' AND NOT j.images_only
   RETURNING j.article_id,a.url`, j.Operation, j.Token, until, redirect, hops).Scan(&id, &original)
		if errors.Is(err, pgx.ErrNoRows) {
			return store.ErrLease
		}
		if err != nil {
			return err
		}
		if redirect != "" && (target.ArticleID() != id || target.IsGeneric() && target.URL != original) {
			return store.ErrInvalid
		}
		if check != nil {
			if err := recordPageFailure(ctx, tx, j, check); err != nil {
				return err
			}
		}
		tag, err := tx.Exec(ctx, `UPDATE public.jobs j SET `+cancelJob+` FROM public.batches b
			WHERE j.operation_id=$1 AND j.batch_id=b.id AND b.state='stopped'`, j.Operation)
		cancelled = tag.RowsAffected() == 1
		return err
	})
	return cancelled && err == nil, err
}
