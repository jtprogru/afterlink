package postgres

import (
	"context"
	"crypto/rand"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jtprogru/afterlink/internal/archive"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

// SaveBrowserHTML publishes the local pair before acknowledging the upload.
// A lost request can be resumed with the same bytes after the old lease expires.
func (l *Library) SaveBrowserHTML(ctx context.Context, id source.ArticleID, expected int64, raw []byte, seq ...int64) (int64, error) {
	_, current, busy, err := l.ArticleTarget(ctx, id)
	if err != nil {
		return 0, err
	}
	if current != expected {
		return 0, store.ErrConflict
	}
	var job Job
	if busy {
		h, err := archive.Describe(id, "html", "manual", raw)
		if err != nil {
			return 0, err
		}
		var operation string
		err = l.conn.QueryRow(ctx, `SELECT operation_id FROM public.jobs WHERE article_id=$1 AND finished_at IS NULL
   AND html_origin='manual' AND legacy_operation IS NULL AND coalesce(expected_snapshot_id,0)=$2 AND html_size=$3 AND html_sha256=$4
   AND lease_until<=clock_timestamp()`, id, expected, h.Size, h.SHA256).Scan(&operation)
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, store.ErrConflict
		}
		if err != nil {
			return 0, err
		}
		job, err = l.reclaim(ctx, operation, id, seq)
		if err != nil {
			return 0, err
		}
		if err := l.RetryManual(ctx, job, raw); err != nil {
			return 0, err
		}
	} else {
		job, err = l.PrepareManual(ctx, id, expected, raw, seq...)
		if err != nil {
			return 0, err
		}
	}
	return l.Publish(ctx, job)
}

// QueueRebuild retains the original HTML owner, including after a retry or a prior rebuild.
func (l *Library) QueueRebuild(ctx context.Context, id source.ArticleID, expected int64, seq ...int64) error {
	if expected <= 0 {
		return store.ErrInvalid
	}
	return l.writeCard(ctx, id, seq, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `INSERT INTO public.jobs(operation_id,article_id,expected_snapshot_id,html_origin,html_source,rebuild)
   SELECT $1,a.id,s.id,'auto',h.operation_id,true FROM public.articles a
   JOIN public.snapshots s ON s.id=a.current_snapshot_id AND s.article_id=a.id
   JOIN public.jobs j ON j.operation_id=s.operation_id
   JOIN public.jobs h ON h.operation_id=coalesce(j.html_source,j.operation_id)
   JOIN public.artifacts b ON b.id=s.html_id AND b.article_id=a.id AND b.kind='html'
   AND b.object_key=h.html_key AND b.sha256=h.html_sha256 AND b.size=h.html_size AND b.html_origin=h.html_origin
   WHERE a.id=$2 AND s.id=$3 AND h.html_confirmed
   ON CONFLICT (article_id) WHERE finished_at IS NULL DO NOTHING`, rand.Text(), id, expected)
		if err == nil && tag.RowsAffected() != 1 {
			return store.ErrConflict
		}
		return err
	})
}
