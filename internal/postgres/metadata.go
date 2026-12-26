package postgres

import (
	"context"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

// UpdateMetadata edits the current searchable projection, not the archived snapshot.
func (l *Library) UpdateMetadata(ctx context.Context, id source.ArticleID, expected int64, title, author string) error {
	title, author = strings.TrimSpace(title), strings.TrimSpace(author)
	if _, err := source.ParseArticleID(string(id)); err != nil || expected < 0 || title == "" {
		return store.ErrInvalid
	}
	for _, field := range []string{title, author} {
		if len(field) > 64<<10 || !utf8.ValidString(field) || strings.ContainsRune(field, 0) {
			return store.ErrInvalid
		}
	}
	return l.write(ctx, func(tx pgx.Tx) error {
		var d document
		err := d.scan(tx.QueryRow(ctx, currentDocument+currentSource+` WHERE a.id=$1 AND a.revision=$2`, id, expected))
		if errors.Is(err, pgx.ErrNoRows) {
			return store.ErrConflict
		}
		if err != nil || d.Title == title && d.Author == author {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO public.metadata_overrides(article_id,snapshot_id,title,author)
			VALUES($1,$2,$3,$4) ON CONFLICT(article_id,snapshot_id) DO UPDATE SET title=excluded.title,author=excluded.author`,
			id, d.SnapshotID, title, author)
		if err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `WITH updated AS (
			UPDATE public.articles SET revision=revision+1 WHERE id=$1 AND revision=$2 AND current_snapshot_id=$3
			RETURNING id,revision,current_snapshot_id)
			INSERT INTO public.outbox(article_id,revision,snapshot_id) SELECT * FROM updated`, id, expected, d.SnapshotID)
		if err == nil && tag.RowsAffected() != 1 {
			return store.ErrConflict
		}
		return err
	})
}
