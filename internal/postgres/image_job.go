package postgres

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

func imageTarget(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, j Job) (source.ArticleID, int64, error) {
	var id source.ArticleID
	var version int64
	err := q.QueryRow(ctx, `SELECT j.article_id, CASE WHEN j.images_only AND a.current_snapshot_id=j.expected_snapshot_id
		THEN j.expected_snapshot_id ELSE 0 END
		FROM public.jobs j JOIN public.articles a ON a.id=j.article_id
		WHERE j.operation_id=$1 AND j.token=$2 AND j.lease_until>clock_timestamp()`, j.Operation, j.Token).Scan(&id, &version)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", 0, store.ErrLease
	}
	if err == nil && version == 0 {
		return "", 0, store.ErrConflict
	}
	return id, version, err
}

// ImageSource never falls back to the publisher, even for an automatic snapshot.
func (l *Library) ImageSource(ctx context.Context, j Job) (source.Address, []byte, error) {
	id, version, err := imageTarget(ctx, l.conn, j)
	if err != nil {
		return source.Address{}, nil, err
	}
	a, err := l.address(ctx, id)
	if err != nil {
		return source.Address{}, nil, err
	}
	raw, err := l.ReadSnapshot(ctx, id, version, "html")
	return a, raw, err
}

func (l *Library) FinishImages(ctx context.Context, j Job, incomplete bool) error {
	return l.write(ctx, func(tx pgx.Tx) error {
		if _, _, err := imageTarget(ctx, tx, j); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `UPDATE public.jobs SET finished_at=clock_timestamp(),token=NULL,lease_until=NULL,images_incomplete=$3
			WHERE operation_id=$1 AND token=$2 AND lease_until>clock_timestamp()`, j.Operation, j.Token, incomplete)
		if err == nil && tag.RowsAffected() != 1 {
			return store.ErrLease
		}
		return err
	})
}
