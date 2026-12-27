package postgres

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jtprogru/afterlink/internal/feeds"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

type observation struct {
	store.FeedCandidate
	keys     []string
	earliest *time.Time
}

// Сохраняем порядок первого появления, но проверяем возраст по всем псевдонимам.
func observations(issue store.FeedIssue) ([]*observation, error) {
	var ordered []*observation
	byDigest := make(map[string]*observation)
	keys := make(map[string]string)
	for _, item := range issue.Candidates {
		if item.Digest != feeds.Digest(item.Identity) || item.Key == "" {
			return nil, store.ErrInvalid
		}
		a, err := source.Resolve(item.URL)
		if err == nil {
			if a != item.Address || store.ArticleIdentity(a) != item.Identity {
				return nil, store.ErrConflict
			}
		} else if !errors.Is(err, source.ErrUnsupported) || item.Identity != "url:"+item.URL || item.Address != (source.Address{}) {
			return nil, store.ErrInvalid
		}
		o := byDigest[item.Digest]
		if o == nil {
			o = &observation{FeedCandidate: item}
			ordered = append(ordered, o)
			byDigest[item.Digest] = o
		} else if o.Identity != item.Identity {
			return nil, store.ErrConflict
		}
		o.Meta.Title = cmp.Or(o.Meta.Title, item.Meta.Title)
		o.Meta.Author = cmp.Or(o.Meta.Author, item.Meta.Author)
		if item.Meta.PublishedAt != "" {
			date, err := time.Parse(time.RFC3339, item.Meta.PublishedAt)
			if err != nil {
				return nil, store.ErrInvalid
			}
			if o.earliest == nil || date.Before(*o.earliest) {
				o.earliest = &date
				o.Meta.PublishedAt = item.Meta.PublishedAt
			}
		}
		key := feeds.Digest(item.Key)
		if prev, ok := keys[key]; ok {
			if prev != item.Digest {
				return nil, store.ErrConflict
			}
			continue
		}
		keys[key] = item.Digest
		o.keys = append(o.keys, key)
	}
	return ordered, nil
}

type feedCounts struct{ duplicates, old, added, library, links int }

func (l *Library) AcceptFeed(ctx context.Context, f store.FeedLease, clock func() time.Time, issue store.FeedIssue) (string, int64, error) {
	if issue.Format == "" && (issue.ImportCurrent || f.Priming || f.ETag == "" && f.Modified == "" || len(issue.Candidates) != 0) || issue.Format != "" && issue.Format != "RSS" && issue.Format != "Atom" {
		return "", 0, store.ErrInvalid
	}
	items, err := observations(issue)
	if err != nil {
		return "", 0, err
	}
	var next int64
	summary := "304: без изменений"
	err = l.write(ctx, func(tx pgx.Tx) error {
		now := clock().UnixMilli()
		var owned bool
		err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM public.feeds WHERE `+feedOwner+`
			AND url=$5 AND url_digest=$6 AND host=$7 AND enabled_at=$8 AND (state='priming')=$9
			AND attempts=$10 AND interval_minutes*60000=$11)`, f.ID, f.Revision, f.Token, now, f.URL, f.URLDigest, f.Host, f.EnabledAt, f.Priming, f.Attempts+1, f.Interval).Scan(&owned)
		if err != nil {
			return err
		}
		if !owned {
			return store.ErrLease
		}
		if issue.Format != "" {
			aliases := make(legacyAliases)
			for _, item := range issue.Candidates {
				aliases.add(item.Address, item.URL)
			}
			if err := aliases.adopt(ctx, tx); err != nil {
				return err
			}
			c := feedCounts{duplicates: len(issue.Candidates) - len(items)}
			for _, item := range items {
				if err := c.observe(ctx, tx, f, item, now, issue.ImportCurrent); err != nil {
					return err
				}
			}
			summary = fmt.Sprintf("Записей: %d; повторы: %d; неверные: %d; неподдерживаемая база: %d; нет адаптера: %d; старые: %d; новые: %d; в библиотеке: %d; связи: %d", issue.Read, c.duplicates, issue.Invalid, issue.UnsupportedBase, issue.Unsupported, c.old, c.added, c.library, c.links)
		}
		now = clock().UnixMilli()
		next = now + f.Interval
		return updateFeed(ctx, tx, f, now, `lease_token=NULL,lease_until=NULL,state='active',
			baseline_at=coalesce(baseline_at,$4), revision=revision+CASE WHEN state='priming' THEN 1 ELSE 0 END,
			format=coalesce(nullif($5,''),format),etag=nullif($6,''),last_modified=nullif($7,''),
			last_success_at=$4,next_poll_at=$8,retry_at=NULL,error_count=0,error_code=NULL,attempts=0,summary=$9`, issue.Format, issue.ETag, issue.Modified, next, summary)
	})
	if err != nil {
		return "", 0, err
	}
	return summary, next, nil
}

func (c *feedCounts) observe(ctx context.Context, tx pgx.Tx, f store.FeedLease, o *observation, now int64, current bool) error {
	var fresh bool
	err := tx.QueryRow(ctx, `INSERT INTO public.feed_seen AS s VALUES ($1,$2,$3,$3)
		ON CONFLICT(feed_id,identity_digest) DO UPDATE SET last_seen_at=greatest(s.last_seen_at,$3)
		RETURNING old.feed_id IS NULL`, f.ID, o.Digest, now).Scan(&fresh)
	if err != nil {
		return err
	}
	// Основной SELECT видит прежние ключи, RETURNING — только новые. Чужой ключ не попадёт ни туда, ни туда.
	var matched int
	err = tx.QueryRow(ctx, `WITH added_keys AS (
		INSERT INTO public.feed_keys SELECT $1,key,$2 FROM unnest($3::text[]) key
		ON CONFLICT(feed_id,item_key_digest) DO NOTHING RETURNING 1)
		SELECT (SELECT count(*) FROM added_keys) + (SELECT count(*) FROM public.feed_keys
			WHERE feed_id=$1 AND identity_digest=$2 AND item_key_digest=ANY($3::text[]))`, f.ID, o.Digest, o.keys).Scan(&matched)
	if err != nil {
		return err
	}
	if matched != len(o.keys) {
		return store.ErrConflict
	}
	eligible := false
	switch {
	case current:
		eligible = true
	case !fresh:
		c.duplicates++
	case !f.Priming && o.earliest != nil && o.earliest.UnixMilli() < f.EnabledAt:
		c.old++
	default:
		eligible = true
	}
	var linked *source.ArticleID
	if o.Address.Adapter != "" {
		exists, err := existingArticle(ctx, tx, o.Address)
		if err != nil {
			return err
		}
		if exists {
			id := o.Address.ArticleID()
			linked = &id
		}
	}
	var id int64
	var identity string
	var previous *source.ArticleID
	err = tx.QueryRow(ctx, `SELECT discovery_id,identity,article_id FROM public.discoveries WHERE identity_digest=$1`, o.Digest).Scan(&id, &identity, &previous)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		if !eligible {
			return nil
		}
		err = tx.QueryRow(ctx, `INSERT INTO public.discoveries(identity,identity_digest,url,title,author,published_at,first_seen_at,last_seen_at,article_id)
			VALUES($1,$2,$3,$4,$5,nullif($6,''),$7,$7,$8) RETURNING discovery_id`, o.Identity, o.Digest, o.URL, o.Meta.Title, o.Meta.Author, o.Meta.PublishedAt, now, linked).Scan(&id)
		if linked != nil {
			c.library++
		} else {
			c.added++
		}
	case err != nil:
		return err
	default:
		if identity != o.Identity || previous != nil && (linked == nil || *linked != *previous) {
			return store.ErrConflict
		}
		if eligible {
			c.duplicates++
		}
		_, err = tx.Exec(ctx, `UPDATE public.discoveries SET last_seen_at=greatest(last_seen_at,$2),
			title=coalesce(nullif(title,''),$3),author=coalesce(nullif(author,''),$4),
			published_at=coalesce(published_at,nullif($5,'')),article_id=$6 WHERE discovery_id=$1`, id, now, o.Meta.Title, o.Meta.Author, o.Meta.PublishedAt, linked)
	}
	if err != nil {
		return err
	}
	// Первый выпуск другой ленты мог встретить эту статью до появления находки.
	var added int
	err = tx.QueryRow(ctx, `WITH origins AS (
		INSERT INTO public.discovery_origins AS d SELECT $1,feed_id,first_seen_at,last_seen_at FROM public.feed_seen WHERE identity_digest=$2
		ON CONFLICT(discovery_id,feed_id) DO UPDATE SET last_seen_at=excluded.last_seen_at
		WHERE excluded.last_seen_at IS NOT NULL AND (d.last_seen_at IS NULL OR d.last_seen_at < excluded.last_seen_at)
		RETURNING old.feed_id IS NULL AS added),
		relinked AS (UPDATE public.discoveries SET origin_removed=false
			WHERE discovery_id=$1 AND origin_removed AND EXISTS (SELECT FROM origins WHERE added))
		SELECT count(*) FROM origins WHERE added`, id, o.Digest).Scan(&added)
	c.links += added
	return err
}
