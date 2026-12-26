package postgres

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

func (l *Library) ReactionsEnabled() bool { return l.reactions }

// Сравниваем выбор под блокировкой библиотеки. Повтор уже принятой формы ничего не меняет.
func (l *Library) SetReaction(ctx context.Context, id int64, expected, reaction string) error {
	if !l.reactions || id < 1 || !store.ValidReaction(expected) || !store.ValidReaction(reaction) {
		return store.ErrInvalid
	}
	return l.write(ctx, func(tx pgx.Tx) error {
		var current string
		err := tx.QueryRow(ctx, `SELECT coalesce(reaction,'none') FROM public.discoveries WHERE discovery_id=$1`, id).Scan(&current)
		if errors.Is(err, pgx.ErrNoRows) {
			return store.ErrNotFound
		}
		if err != nil || current == reaction {
			return err
		}
		if current != expected {
			return store.ErrConflict
		}
		_, err = tx.Exec(ctx, `UPDATE public.discoveries SET reaction=nullif($2,'none') WHERE discovery_id=$1`, id, reaction)
		return err
	})
}

// A manual or API addition links a discovery without rewriting the user's decision.
func (l *Library) DecideDiscovery(ctx context.Context, id int64, expected, action string, now int64) error {
	next, err := store.NextDecision(expected, action)
	if err != nil {
		return err
	}
	return l.write(ctx, func(tx pgx.Tx) error {
		var current, identity, raw string
		var linked *string
		var meta source.Metadata
		err := tx.QueryRow(ctx, `SELECT decision,identity,url,article_id,title,author,coalesce(published_at,'')
			FROM public.discoveries WHERE discovery_id=$1`, id).Scan(&current, &identity, &raw, &linked, &meta.Title, &meta.Author, &meta.PublishedAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return store.ErrNotFound
		}
		if err != nil {
			return err
		}
		if current != expected && current != next {
			return store.ErrConflict
		}
		if action == "save" {
			a, err := source.Resolve(raw)
			if err != nil {
				return store.ErrInvalid
			}
			legacy := linked == nil && store.LegacyDiscovery(a, identity, raw)
			if !legacy && store.ArticleIdentity(a) != identity || linked != nil && *linked != string(a.ArticleID()) {
				return store.ErrConflict
			}
			aliases := make(legacyAliases)
			aliases.add(a, raw)
			if err := aliases.adopt(ctx, tx); err != nil {
				return err
			}
			if _, err := l.addArticle(ctx, tx, a, "inbox", meta, now); err != nil {
				return err
			}
			if linked != nil {
				return nil
			}
		} else if linked != nil {
			return store.ErrConflict
		}
		if current == next {
			return nil
		}
		_, err = tx.Exec(ctx, `UPDATE public.discoveries SET decision=$2 WHERE discovery_id=$1`, id, next)
		return err
	})
}
