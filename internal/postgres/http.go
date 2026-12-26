package postgres

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jtprogru/afterlink/internal/httpclient"
	"github.com/jtprogru/afterlink/internal/store"
)

type jobGate struct {
	library *Library
	job     Job
	attempt int
}

// HTTPGate разрешает запросы только к группе адаптера статьи задания.
func (l *Library) HTTPGate(j Job) httpclient.Gate {
	return jobGate{library: l, job: j}
}

// PageGate counts only the first authorized HTML request, not redirects or images.
func (l *Library) PageGate(j Job, attempt int) httpclient.Gate {
	if attempt <= 0 {
		attempt = -1
	}
	return jobGate{library: l, job: j, attempt: attempt}
}

func (g jobGate) Reserve(ctx context.Context, groups []string, clock func() int64, spacing int64) (int64, error) {
	if len(groups) != 1 || spacing <= 0 || clock == nil || g.attempt < 0 || g.attempt > 8 {
		return 0, store.ErrInvalid
	}
	var blocked int64
	err := g.library.write(ctx, func(tx pgx.Tx) error {
		var until int64
		err := tx.QueryRow(ctx, `SELECT coalesce(h.until,0) FROM public.jobs j
			JOIN public.articles a ON a.id=j.article_id
			LEFT JOIN public.http_limits h ON h.key=a.adapter
			WHERE j.operation_id=$1 AND j.token=$2 AND a.adapter=$3
			AND NOT j.rebuild AND j.finished_at IS NULL AND j.lease_until>clock_timestamp()
			AND a.current_snapshot_id IS NOT DISTINCT FROM j.expected_snapshot_id`,
			g.job.Operation, g.job.Token, groups[0]).Scan(&until)
		if errors.Is(err, pgx.ErrNoRows) {
			return store.ErrLease
		}
		if err != nil {
			return err
		}
		// Sample after waiting for the library lock, not before checking the bucket.
		now := clock()
		next := now + spacing
		if next <= now {
			return store.ErrInvalid
		}
		if until > now {
			blocked = until
			return nil
		}
		// A page with many images can outlive the original five-minute lease.
		tag, err := tx.Exec(ctx, `UPDATE public.jobs SET lease_until=clock_timestamp()+interval '5 minutes',
			attempts=CASE WHEN $3::int=0 THEN attempts ELSE $3 END,redirect_url='',redirect_hops=0
			WHERE operation_id=$1 AND token=$2 AND lease_until>clock_timestamp()
			AND ($3=0 OR (html_origin='auto' AND NOT images_only AND attempts=$3-1 AND redirect_hops=0
			AND NOT html_confirmed AND html_source IS NULL AND checkpoint_id IS NULL AND md_key IS NULL))`, g.job.Operation, g.job.Token, g.attempt)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return store.ErrLease
		}
		_, err = tx.Exec(ctx, `INSERT INTO public.http_limits(key,until,reason) VALUES ($1,$2,'spacing')
			ON CONFLICT(key) DO UPDATE SET until=excluded.until,reason=excluded.reason`, groups[0], next)
		return err
	})
	return blocked, err
}

func (g jobGate) Extend(ctx context.Context, groups []string, until int64) error {
	if len(groups) != 1 {
		return store.ErrInvalid
	}
	return g.library.write(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `INSERT INTO public.http_limits AS h (key,until,reason)
			SELECT a.adapter,$3,'rate_limit' FROM public.jobs j JOIN public.articles a ON a.id=j.article_id
			WHERE j.operation_id=$1 AND a.adapter=$2
			ON CONFLICT(key) DO UPDATE SET until=greatest(h.until,excluded.until),
			reason=CASE WHEN h.until>excluded.until THEN h.reason ELSE excluded.reason END`,
			g.job.Operation, groups[0], until)
		if err == nil && tag.RowsAffected() != 1 {
			return store.ErrLease
		}
		return err
	})
}
