package postgres

import (
	"context"
	"maps"

	"github.com/jackc/pgx/v5"
	"github.com/jtprogru/afterlink/internal/feeds"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

// У одной пары адаптер + ключ статьи могут быть разные канонические URL.
type legacyAliases map[string]map[string]bool

func (aliases legacyAliases) add(a source.Address, raw string) {
	keys := store.LegacyKeys(a, raw)
	if keys == nil {
		return
	}
	identity := store.ArticleIdentity(a)
	if old := aliases[identity]; old != nil {
		maps.Copy(old, keys)
	} else {
		aliases[identity] = keys
	}
}

// Под блокировкой библиотеки, один проход по старым находкам на весь выпуск или ввод.
func (aliases legacyAliases) adopt(ctx context.Context, tx pgx.Tx) error {
	if len(aliases) == 0 {
		return nil
	}
	patterns := store.LegacyDomains()
	for i, host := range patterns {
		patterns[i] = "url:https://" + host + "/%"
	}
	rows, err := tx.Query(ctx, `SELECT identity,url FROM public.discoveries WHERE identity LIKE ANY($1::text[])`, patterns)
	if err != nil {
		return err
	}
	defer rows.Close()
	legacy := make(map[string]string)
	for rows.Next() {
		var key, raw string
		if err := rows.Scan(&key, &raw); err != nil {
			return err
		}
		a, err := source.Resolve(raw)
		identity := store.ArticleIdentity(a)
		if err != nil || aliases[identity] == nil {
			continue
		}
		if legacy[identity] != "" || !store.LegacyDiscovery(a, key, raw) {
			return store.ErrConflict
		}
		legacy[identity] = key
		aliases.add(a, raw)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	var from, to []string
	for identity, old := range aliases {
		digest := feeds.Digest(identity)
		if key := legacy[identity]; key != "" {
			tag, err := tx.Exec(ctx, `UPDATE public.discoveries SET identity=$1,identity_digest=$2
				WHERE identity_digest=$3 AND identity=$4 AND article_id IS NULL
				AND NOT EXISTS(SELECT FROM public.discoveries WHERE identity_digest=$2)`, identity, digest, feeds.Digest(key), key)
			if err != nil {
				return err
			}
			if tag.RowsAffected() != 1 {
				return store.ErrConflict
			}
		}
		for key := range old {
			from, to = append(from, feeds.Digest(key)), append(to, digest)
		}
	}
	// FK feed_keys → feed_seen: сначала создаём цель для каждой ленты, потом переключаем все ключи.
	const pairs = `unnest($1::text[],$2::text[]) AS p(src,dst)`
	tag, err := tx.Exec(ctx, `INSERT INTO public.feed_seen AS s
		SELECT feed_id,p.dst,min(first_seen_at),max(last_seen_at) FROM public.feed_seen
		JOIN `+pairs+` ON identity_digest=p.src GROUP BY feed_id,p.dst
		ON CONFLICT(feed_id,identity_digest) DO UPDATE SET first_seen_at=least(s.first_seen_at,excluded.first_seen_at),
		last_seen_at=greatest(s.last_seen_at,excluded.last_seen_at)`, from, to)
	if err != nil || tag.RowsAffected() == 0 {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE public.feed_keys SET identity_digest=p.dst FROM `+pairs+` WHERE identity_digest=p.src`, from, to); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `DELETE FROM public.feed_seen WHERE identity_digest=ANY($1)`, from)
	return err
}
