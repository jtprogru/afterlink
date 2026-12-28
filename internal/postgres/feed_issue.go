package postgres

import (
	"cmp"
	"context"
	"slices"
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
		if err := item.ValidateIdentity(); err != nil {
			return nil, err
		}
		o := byDigest[item.Digest]
		if o == nil {
			o = &observation{FeedCandidate: item}
			ordered = append(ordered, o)
			byDigest[item.Digest] = o
		} else if o.Identity != item.Identity || item.Address.IsGeneric() && o.URL != item.URL {
			return nil, store.ErrConflict
		}
		// Два пути к одной статье могут принадлежать разным разделам.
		for _, scope := range item.Matches {
			if !slices.Contains(o.Matches, scope) {
				o.Matches = append(o.Matches, scope)
			}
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

func (l *Library) AcceptFeed(ctx context.Context, f store.FeedLease, clock func() time.Time, issue store.FeedIssue) (store.FeedSummary, int64, error) {
	if issue.ImportCurrent && !f.Direct {
		return store.FeedSummary{}, 0, store.ErrInvalid
	}
	if issue.Format == "" && (issue.ImportCurrent || f.NeedsFullIssue() || f.ETag == "" && f.Modified == "" || len(issue.Candidates) != 0) || issue.Format != "" && issue.Format != "RSS" && issue.Format != "Atom" {
		return store.FeedSummary{}, 0, store.ErrInvalid
	}
	items, err := observations(issue)
	if err != nil {
		return store.FeedSummary{}, 0, err
	}
	var next int64
	summary := issue.Summary()
	summary.Scoped, summary.Outside = len(f.Scopes) > 0, issue.Outside
	err = l.write(ctx, func(tx pgx.Tx) error {
		now := clock().UnixMilli()
		var owned bool
		err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM public.feeds WHERE `+feedOwner+`
			AND url=$5 AND url_digest=$6 AND host=$7 AND attempts=$8 AND interval_minutes*60000=$9)`,
			f.ID, f.Revision, f.Token, now, f.URL, f.URLDigest, f.Host, f.Attempts+1, f.Interval).Scan(&owned)
		if err != nil {
			return err
		}
		if !owned {
			return store.ErrLease
		}
		if err := checkParticipants(ctx, tx, f); err != nil {
			return err
		}
		if issue.Format != "" {
			aliases := make(legacyAliases)
			for _, item := range issue.Candidates {
				aliases.add(item.Address, item.URL)
			}
			if err := aliases.adopt(ctx, tx); err != nil {
				return err
			}
			summary.Duplicates = len(issue.Candidates) - len(items)
			for _, item := range items {
				if err := observeFeed(ctx, tx, f, item, now, issue.ImportCurrent, &summary); err != nil {
					return err
				}
			}
		}
		now = clock().UnixMilli()
		next = now + f.Interval
		if f.NeedsFullIssue() {
			if _, err := tx.Exec(ctx, `UPDATE public.subscriptions SET state='active',baseline_at=$2,revision=revision+1
				WHERE feed_id=$1 AND state='priming'`, f.ID, now); err != nil {
				return err
			}
		}
		return updateFeed(ctx, tx, f, now, `lease_token=NULL,lease_until=NULL,
			revision=revision+CASE WHEN $10 THEN 1 ELSE 0 END,
			format=coalesce(nullif($5,''),format),etag=nullif($6,''),last_modified=nullif($7,''),
			last_success_at=$4,next_poll_at=$8,retry_at=NULL,error_count=0,error_code=NULL,attempts=0,summary=$9`, issue.Format, issue.ETag, issue.Modified, next, summary.String(), f.NeedsFullIssue())
	})
	if err != nil {
		return store.FeedSummary{}, 0, err
	}
	return summary, next, nil
}

func observeFeed(ctx context.Context, tx pgx.Tx, f store.FeedLease, o *observation, now int64, current bool, c *store.FeedSummary) error {
	var sections []int64
	for _, scope := range o.Matches {
		if !slices.Contains(f.Scopes, scope) {
			return store.ErrLease
		}
		sections = append(sections, scope.ID)
	}
	if !f.Direct && len(sections) == 0 {
		return store.ErrInvalid
	}
	rows, err := tx.Query(ctx, `WITH seen AS (
		INSERT INTO public.feed_seen AS s VALUES ($1,$2,$3,$3)
		ON CONFLICT(feed_id,identity_digest) DO UPDATE SET last_seen_at=greatest(s.last_seen_at,$3)
		RETURNING feed_id,identity_digest), observed AS (
		INSERT INTO public.subscription_seen AS ss SELECT subscription_id,feed_id,identity_digest,$3,$3
		FROM seen JOIN public.subscriptions USING(feed_id) WHERE state IN ('active','priming')
		AND (source_id IS NULL OR subscription_id=ANY($4::bigint[]))
		ON CONFLICT(subscription_id,identity_digest) DO UPDATE SET last_seen_at=greatest(ss.last_seen_at,$3)
		RETURNING subscription_id,old.subscription_id IS NULL AS fresh)
		SELECT subscription_id,source_id IS NULL,state='priming',enabled_at,fresh,
		CASE WHEN source_id IS NOT NULL AND NOT fresh THEN EXISTS (
			SELECT FROM public.discovery_origins o JOIN public.discoveries d USING(discovery_id)
			WHERE o.subscription_id=s.subscription_id AND d.identity_digest=$2) ELSE false END
		FROM observed JOIN public.subscriptions s USING(subscription_id)`, f.ID, o.Digest, now, sections)
	if err != nil {
		return err
	}
	var sub, enabled int64
	var direct, priming, fresh, sent, baseline, old, eligible bool
	var deliver []int64
	_, err = pgx.ForEachRow(rows, []any{&sub, &direct, &priming, &enabled, &fresh, &sent}, func() error {
		switch {
		case direct && current:
			eligible = true
		case !direct && priming:
			baseline = true
		case !fresh:
			if sent {
				deliver = append(deliver, sub)
			}
		case !priming && o.earliest != nil && o.earliest.UnixMilli() < enabled:
			old = true
		default:
			eligible = true
			if !direct {
				deliver = append(deliver, sub)
			}
		}
		return nil
	})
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
	if baseline {
		c.Baseline++
	}
	if old {
		c.Old++
	}
	if !eligible && !baseline && !old {
		c.Duplicates++
	}
	if !f.Direct && len(deliver) == 0 {
		return nil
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
	id, _, err := existingDiscovery(ctx, tx, o.Identity, o.Address, linked)
	if err != nil {
		return err
	}
	if id == 0 {
		if !eligible {
			return nil
		}
		err = tx.QueryRow(ctx, `INSERT INTO public.discoveries(identity,identity_digest,url,title,author,published_at,first_seen_at,last_seen_at,article_id)
			VALUES($1,$2,$3,$4,$5,nullif($6,''),$7,$7,$8) RETURNING discovery_id`, o.Identity, o.Digest, o.URL, o.Meta.Title, o.Meta.Author, o.Meta.PublishedAt, now, linked).Scan(&id)
		if linked != nil {
			c.Library++
		} else {
			c.Added++
		}
	} else {
		if eligible {
			c.Duplicates++
		}
		_, err = tx.Exec(ctx, `UPDATE public.discoveries SET last_seen_at=greatest(last_seen_at,$2),
			title=coalesce(nullif(title,''),$3),author=coalesce(nullif(author,''),$4),
			published_at=coalesce(published_at,nullif($5,'')),article_id=$6 WHERE discovery_id=$1`, id, now, o.Meta.Title, o.Meta.Author, o.Meta.PublishedAt, linked)
	}
	if err != nil {
		return err
	}
	// Обратная привязка допустима только для прямых. Граница раздела не даёт происхождения.
	var added int
	err = tx.QueryRow(ctx, `WITH origins AS (
		INSERT INTO public.discovery_origins AS d (discovery_id,feed_id,first_seen_at,last_seen_at,subscription_id)
		SELECT $1,feed_id,ss.first_seen_at,ss.last_seen_at,subscription_id FROM public.subscription_seen ss
		JOIN public.subscriptions USING(subscription_id,feed_id) WHERE identity_digest=$2
		AND (source_id IS NULL OR subscription_id=ANY($3::bigint[]))
		ON CONFLICT(discovery_id,subscription_id) DO UPDATE SET last_seen_at=excluded.last_seen_at
		WHERE excluded.last_seen_at IS NOT NULL AND (d.last_seen_at IS NULL OR d.last_seen_at < excluded.last_seen_at)
		RETURNING old.feed_id IS NULL AS added),
		relinked AS (UPDATE public.discoveries SET origin_removed=false
			WHERE discovery_id=$1 AND origin_removed AND EXISTS (SELECT FROM origins WHERE added))
		SELECT count(*) FROM origins WHERE added`, id, o.Digest, deliver).Scan(&added)
	c.Links += added
	return err
}
