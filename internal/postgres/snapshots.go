package postgres

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jtprogru/afterlink/internal/archive"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

// ReadSnapshot resolves the key from a registered version, never from user input.
func (l *Library) ReadSnapshot(ctx context.Context, id source.ArticleID, version int64, kind string) ([]byte, error) {
	if kind != "md" && kind != "html" || version <= 0 {
		return nil, store.ErrInvalid
	}
	if err := l.checkBinding(ctx); err != nil {
		return nil, err
	}
	a := store.Artifact{ArticleID: id, Kind: kind}
	err := l.conn.QueryRow(ctx, `SELECT b.id,b.object_key,b.size,b.sha256,coalesce(b.html_origin,'')
		FROM public.checked_snapshots s JOIN public.artifacts b ON b.article_id=s.article_id
		AND b.id=CASE WHEN $3='html' THEN s.verified_html_id ELSE s.verified_md_id END
		WHERE s.article_id=$1 AND s.id=$2 AND b.kind=$3`, id, version, kind).
		Scan(&a.ID, &a.Key, &a.Size, &a.SHA256, &a.HTMLOrigin)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, store.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return archive.ReadBlobVerified(ctx, l.objects, a)
}
