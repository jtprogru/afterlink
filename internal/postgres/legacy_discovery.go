package postgres

import (
	"context"
	"maps"

	"github.com/jackc/pgx/v5"
	"github.com/jtprogru/afterlink/internal/feeds"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

// Только специальные адаптеры допускают несколько URL у одного ключа статьи.
type legacyAlias struct {
	keys    map[string]bool
	generic bool
}

type legacyAliases map[string]legacyAlias

func (aliases legacyAliases) add(a source.Address, raw string) {
	keys := store.LegacyKeys(a, raw)
	if keys == nil {
		return
	}
	identity := store.ArticleIdentity(a)
	if old := aliases[identity]; old.keys != nil {
		maps.Copy(old.keys, keys)
	} else {
		aliases[identity] = legacyAlias{keys: keys, generic: a.IsGeneric()}
	}
}

// Под блокировкой библиотеки, один проход по старым находкам на весь выпуск или ввод.
func (aliases legacyAliases) adopt(ctx context.Context, tx pgx.Tx) error {
	if len(aliases) == 0 {
		return nil
	}
	var patterns, digests []string
	exact := make(map[string]string)
	for identity, alias := range aliases {
		if alias.generic {
			if len(alias.keys) != 1 {
				return store.ErrConflict
			}
			for key := range alias.keys {
				digest := feeds.Digest(key)
				exact[digest] = identity
				digests = append(digests, digest)
			}
		} else if patterns == nil {
			for _, host := range store.LegacyDomains() {
				patterns = append(patterns, "url:https://"+host+"/%")
			}
		}
	}
	rows, err := tx.Query(ctx, `SELECT identity_digest,identity,url FROM public.discoveries WHERE identity_digest=ANY($1::text[])
		UNION ALL SELECT identity_digest,identity,url FROM public.discoveries WHERE $2::text[] IS NOT NULL AND identity LIKE ANY($2)`, digests, patterns)
	if err != nil {
		return err
	}
	defer rows.Close()
	legacy := make(map[string]string)
	for rows.Next() {
		var digest, key, raw string
		if err := rows.Scan(&digest, &key, &raw); err != nil {
			return err
		}
		if identity, ok := exact[digest]; ok {
			if !aliases[identity].keys[key] || key != "url:"+raw {
				return store.ErrConflict
			}
			legacy[identity] = key
			continue
		}
		a, err := source.Resolve(raw)
		identity := store.ArticleIdentity(a)
		if err != nil || aliases[identity].keys == nil || a.IsGeneric() {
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
		for key := range old.keys {
			from, to = append(from, feeds.Digest(key)), append(to, digest)
		}
	}
	// Сначала создаём цель в feed_seen для обеих ссылок: feed_keys и subscription_seen.
	const pairs = `unnest($1::text[],$2::text[]) AS p(src,dst)`
	tag, err := tx.Exec(ctx, `INSERT INTO public.feed_seen AS s
		SELECT feed_id,p.dst,min(first_seen_at),max(last_seen_at) FROM public.feed_seen
		JOIN `+pairs+` ON identity_digest=p.src GROUP BY feed_id,p.dst
		ON CONFLICT(feed_id,identity_digest) DO UPDATE SET first_seen_at=least(s.first_seen_at,excluded.first_seen_at),
		last_seen_at=greatest(s.last_seen_at,excluded.last_seen_at)`, from, to)
	if err != nil || tag.RowsAffected() == 0 {
		return err
	}
	// Старый и новый link: должны принадлежать своей публикации во всех лентах.
	var conflict bool
	err = tx.QueryRow(ctx, `WITH active AS (
		SELECT src,dst FROM `+pairs+` WHERE EXISTS (SELECT FROM public.feed_seen WHERE identity_digest=p.src)),
		digests AS (SELECT src AS digest FROM active UNION SELECT dst FROM active)
		SELECT EXISTS (SELECT FROM digests JOIN public.feed_keys k
			ON k.item_key_digest=encode(sha256(convert_to('link:'||digest,'UTF8')),'hex')
			WHERE k.identity_digest<>digest)`, from, to).Scan(&conflict)
	if err != nil {
		return err
	}
	if conflict {
		return store.ErrConflict
	}
	if _, err := tx.Exec(ctx, `WITH moved AS (
		DELETE FROM public.feed_keys k USING `+pairs+`
		WHERE k.identity_digest=p.src AND k.item_key_digest=encode(sha256(convert_to('link:'||p.src,'UTF8')),'hex')
		RETURNING k.feed_id,p.dst)
		INSERT INTO public.feed_keys SELECT feed_id,encode(sha256(convert_to('link:'||dst,'UTF8')),'hex'),dst FROM moved
		ON CONFLICT(feed_id,item_key_digest) DO NOTHING`, from, to); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE public.feed_keys SET identity_digest=p.dst FROM `+pairs+` WHERE identity_digest=p.src`, from, to); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `WITH moved AS (
		DELETE FROM public.subscription_seen s USING `+pairs+` WHERE s.identity_digest=p.src
		RETURNING s.subscription_id,s.feed_id,p.dst,s.first_seen_at,s.last_seen_at)
		INSERT INTO public.subscription_seen AS s(subscription_id,feed_id,identity_digest,first_seen_at,last_seen_at)
		SELECT subscription_id,feed_id,dst,min(first_seen_at),max(last_seen_at) FROM moved GROUP BY subscription_id,feed_id,dst
		ON CONFLICT(subscription_id,identity_digest) DO UPDATE SET first_seen_at=least(s.first_seen_at,excluded.first_seen_at),
		last_seen_at=greatest(s.last_seen_at,excluded.last_seen_at)`, from, to); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `DELETE FROM public.feed_seen WHERE identity_digest=ANY($1)`, from)
	return err
}
