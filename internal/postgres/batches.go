package postgres

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

func (l *Library) PreviewBatch(ctx context.Context, limit int64) (store.BatchPreview, error) {
	if limit < 0 {
		return store.BatchPreview{}, store.ErrInvalid
	}
	if err := l.checkBinding(ctx); err != nil {
		return store.BatchPreview{}, err
	}
	return batchPreview(ctx, l.conn, 0, limit)
}

const jobCheck = `a.needs_check OR (s.html_id IS NOT NULL AND h.id IS NULL)`
const retryID = `CASE WHEN failed.failure<>'corrupt' AND NOT (` + jobCheck + `) THEN failed.job_no ELSE 0 END`

// Cancelled retries and replaced reservations aren't new decisions about an article.
const jobCandidates = `FROM public.articles a LEFT JOIN public.snapshots s ON s.article_id=a.id AND s.id=a.current_snapshot_id
		LEFT JOIN public.artifacts h ON h.article_id=a.id AND h.id=s.html_id AND h.kind='html'
		LEFT JOIN LATERAL (
			SELECT j.job_no,j.failure,j.legacy_error,j.images_only,j.html_confirmed OR j.html_source IS NOT NULL AS local_html,
				j.html_origin,j.rebuild,j.legacy_operation,j.legacy_stage,j.legacy_source_failure,j.legacy_updated_at
			FROM public.jobs j WHERE j.article_id=a.id AND j.failure IS NOT NULL AND NOT j.superseded
			AND j.expected_snapshot_id IS NOT DISTINCT FROM a.current_snapshot_id
			AND NOT (coalesce(h.html_origin='manual',false) AND j.failure='unavailable' AND NOT j.images_only)
			AND NOT EXISTS (SELECT FROM public.jobs newer WHERE newer.article_id=a.id AND newer.job_no>j.job_no
				AND newer.finished_at IS NOT NULL AND NOT newer.cancelled AND newer.failure IS NULL
				AND (h.html_origin IS DISTINCT FROM 'manual' OR j.images_only OR NOT newer.images_only))
			ORDER BY j.job_no DESC LIMIT 1) failed ON true`

// После исчерпания временных попыток failure тоже равен unavailable, но без
// подтверждённого отказа unavailable_since не заполняется. Резерв HTML до PUT
// уже имеет html_size, даже когда ещё нет подтверждения, артефакта и снимка.
const missingCopy = `(a.current_snapshot_id IS NULL AND NOT a.needs_check
	AND a.unavailable_since IS NOT NULL AND a.checked_at>=a.unavailable_since AND a.check_error IS NOT NULL
	AND failed.failure='unavailable' AND failed.html_origin='auto' AND NOT failed.images_only AND NOT failed.rebuild
	AND (failed.legacy_operation IS NULL OR failed.legacy_operation IN ('process','refresh'))
	AND ((failed.legacy_stage IS NULL AND failed.legacy_updated_at IS NULL AND a.error IS NULL)
		OR (failed.legacy_operation IS NOT NULL AND failed.legacy_stage='download' AND failed.legacy_source_failure))
	AND NOT EXISTS (SELECT FROM public.jobs j WHERE j.article_id=a.id
		AND (j.finished_at IS NULL OR j.html_size IS NOT NULL OR j.html_source IS NOT NULL))
	AND NOT EXISTS (SELECT FROM public.snapshots v WHERE v.article_id=a.id)
	AND NOT EXISTS (SELECT FROM public.artifacts f WHERE f.article_id=a.id)) IS TRUE`

func batchPreview(ctx context.Context, q interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}, after, limit int64) (store.BatchPreview, error) {
	rows, err := q.Query(ctx, `SELECT a.id,a.seq,a.adapter,coalesce(s.html_id,0),
		EXISTS(SELECT FROM public.jobs WHERE article_id=a.id AND finished_at IS NULL),
		CASE WHEN `+jobCheck+` THEN 'check' WHEN s.md_id IS NOT NULL THEN 'saved' WHEN `+missingCopy+` THEN 'missing' ELSE 'waiting' END,
		failed.failure IS NOT NULL OR `+lastTextFailure+` IS NOT NULL,`+retryID+`,coalesce(o.title,s.metadata->>'Title',a.initial_metadata->>'Title','')
		`+jobCandidates+`
		LEFT JOIN public.metadata_overrides o ON o.snapshot_id=s.id AND o.article_id=a.id
		WHERE a.seq>$1 ORDER BY a.seq`, after)
	if err != nil {
		return store.BatchPreview{}, err
	}
	defer rows.Close()
	return store.BatchCandidates(rows, after, limit)
}

func (l *Library) StartBatch(ctx context.Context, count int64, fingerprint string, now int64) (int64, error) {
	if count < 1 {
		return 0, store.ErrInvalid
	}
	var id int64
	err := l.write(ctx, func(tx pgx.Tx) error {
		p, err := batchPreview(ctx, tx, 0, count)
		if err != nil {
			return err
		}
		if p.Count != count || p.Fingerprint != fingerprint {
			return store.ErrConflict
		}
		id, err = createBatch(ctx, tx, "manual", p.Waiting, now)
		return err
	})
	if err != nil {
		return 0, err
	}
	return id, nil
}

func (l *Library) RetryBatch(ctx context.Context, selected map[source.ArticleID]int64, now int64) (int64, error) {
	var id int64
	err := l.write(ctx, func(tx pgx.Tx) error {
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

const jobHTMLSource = `CASE WHEN f.job_no IS NULL THEN s.operation_id WHEN f.html_confirmed THEN f.operation_id ELSE f.html_source END`

// The caller recomputes eligibility under the library lock. Insert the entire
// selection in seq order, keeping the HTML owner separate from the new lease.
func createBatch(ctx context.Context, tx pgx.Tx, kind string, articles []store.BatchArticle, now int64) (int64, error) {
	var id int64
	if err := tx.QueryRow(ctx, `INSERT INTO public.batches(kind,created_at) VALUES($1,$2) RETURNING id`, kind, now).Scan(&id); err != nil {
		return 0, err
	}
	ids, retries := make([]string, len(articles)), make([]int64, len(articles))
	for i, a := range articles {
		ids[i], retries[i] = string(a.ArticleID), a.FailedJobID
	}
	tag, err := tx.Exec(ctx, `INSERT INTO public.jobs(operation_id,article_id,expected_snapshot_id,html_origin,batch_id,retry_of,images_only,rebuild,html_source)
		SELECT gen_random_uuid()::text,a.id,a.current_snapshot_id,'auto',$1,f.job_no,coalesce(f.images_only,false),coalesce(f.rebuild,false),`+jobHTMLSource+`
		FROM unnest($2::text[],$3::bigint[]) AS chosen(id,retry)
		JOIN public.articles a ON a.id=chosen.id
		LEFT JOIN public.snapshots s ON s.id=a.current_snapshot_id AND s.md_id IS NULL
		LEFT JOIN public.jobs f ON f.article_id=a.id AND f.job_no=chosen.retry AND f.failure IS NOT NULL
		WHERE chosen.retry=0 OR f.expected_snapshot_id IS NOT DISTINCT FROM a.current_snapshot_id AND f.job_no IS NOT NULL
		ORDER BY a.seq`, id, ids, retries)
	if err != nil {
		return 0, err
	}
	if tag.RowsAffected() != int64(len(articles)) {
		return 0, store.ErrConflict
	}
	return id, nil
}

// Сведения об этапе актуальны только до смены состояния перенесённого задания.
const clearLegacyProgress = `legacy_stage=NULL,legacy_error=NULL,legacy_warning=NULL,legacy_updated_at=NULL`

const cancelJob = clearLegacyProgress + `,cancelled=true,finished_at=clock_timestamp(),token=NULL,lease_until=NULL,next_at=0,redirect_url='',redirect_hops=0`

func (l *Library) ControlBatch(ctx context.Context, id int64, action string, _ int64) error {
	return l.write(ctx, func(tx pgx.Tx) error {
		var state string
		var pending bool
		err := tx.QueryRow(ctx, `SELECT state,EXISTS(SELECT FROM public.jobs WHERE batch_id=$1 AND finished_at IS NULL)
			FROM public.batches WHERE id=$1 AND (kind<>'single' OR state='paused')`, id).Scan(&state, &pending)
		if errors.Is(err, pgx.ErrNoRows) {
			return store.ErrNotFound
		}
		if err != nil {
			return err
		}
		if !pending {
			return store.ErrConflict
		}
		switch {
		case action == "pause" && state == "active":
			state = "paused"
		case action == "resume" && state == "paused":
			state = "active"
		case action == "stop" && (state == "active" || state == "paused"):
			state = "stopped"
			if _, err = tx.Exec(ctx, `UPDATE public.jobs SET `+cancelJob+` WHERE batch_id=$1 AND finished_at IS NULL
				AND (lease_until IS NULL OR lease_until<=clock_timestamp())`, id); err != nil {
				return err
			}
		default:
			return store.ErrConflict
		}
		_, err = tx.Exec(ctx, `UPDATE public.batches SET state=$2 WHERE id=$1`, id, state)
		return err
	})
}
