package migrate

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"
	"github.com/jtprogru/afterlink/internal/feeds"
	"github.com/jtprogru/afterlink/internal/httpclient"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

type feedPlan struct {
	count, merged, conflicts, discoveries, origins int64
	feeds, subscriptions, seen, keys, finds, links [][]any
}

// Даже диагностические сообщения драйверов могут содержать адрес или ключ издателя.
func readFeeds(ctx context.Context, db *sql.DB) (feedPlan, error) {
	var p feedPlan
	bases := make(map[int64]*url.URL)
	if p.readSubscriptions(ctx, db, bases) != nil || p.readObservations(ctx, db) != nil || p.readDiscoveries(ctx, db, bases) != nil {
		if ctx.Err() != nil {
			return feedPlan{}, ctx.Err()
		}
		return feedPlan{}, errors.New("не удалось сопоставить подписки, наблюдения и находки")
	}
	p.count, p.discoveries, p.origins = int64(len(p.feeds)), int64(len(p.finds)), int64(len(p.links))
	return p, nil
}

func (p *feedPlan) readSubscriptions(ctx context.Context, db *sql.DB, bases map[int64]*url.URL) error {
	return each(ctx, db, `SELECT f.feed_id,f.url,f.interval_minutes,f.format,f.revision,f.last_attempt_at,f.last_success_at,f.next_poll_at,f.retry_at,
		f.attempts,f.error_count,f.error_code,f.blocked_reason,f.etag,f.last_modified,f.summary,
		count(DISTINCT sub.subscription_id),count(c.host),count(*),
		CASE WHEN min(s.name)=max(s.name) THEN min(s.name) ELSE '' END,
		min(s.name)<>max(s.name) OR min(sub.state)<>max(sub.state) OR min(c.host)<>max(c.host) OR min(c.path_prefix)<>max(c.path_prefix),
		CASE WHEN min(sub.state)='retired' AND max(sub.state)='retired' THEN 'retired' ELSE 'paused' END,
		CASE WHEN count(sub.enabled_at)=count(*) AND min(sub.enabled_at)=max(sub.enabled_at) THEN min(sub.enabled_at) END,
		CASE WHEN count(sub.baseline_at)=count(*) AND min(sub.baseline_at)=max(sub.baseline_at) THEN min(sub.baseline_at) END
		FROM feeds f LEFT JOIN subscriptions sub USING(feed_id) LEFT JOIN sources s USING(source_id)
		LEFT JOIN source_scopes c USING(source_id) GROUP BY f.feed_id ORDER BY f.feed_id`, func(rows *sql.Rows) error {
		var id, interval, revision, next, attempts, failures, subs, scopes, joined int64
		var last, success, retry, enabled, baseline *int64
		var raw, summary, name, state string
		var format, code, blocked, etag, modified sql.NullString
		var conflict bool
		if err := rows.Scan(&id, &raw, &interval, &format, &revision, &last, &success, &next, &retry,
			&attempts, &failures, &code, &blocked, &etag, &modified, &summary,
			&subs, &scopes, &joined, &name, &conflict, &state, &enabled, &baseline); err != nil {
			return err
		}
		u, err := feeds.NormalizeURL(raw)
		if err != nil || u.String() != raw || subs == 0 || scopes != subs || joined != subs || revision < 1 || attempts > 8 || failures > 1<<31-1 ||
			format.Valid && format.String != "RSS" && format.String != "Atom" || len(name) > 512 || strings.ContainsFunc(name, unicode.IsControl) {
			return store.ErrInvalid
		}
		fields := []string{name, code.String, blocked.String, etag.String, modified.String, summary}
		if !validPGText(fields...) || feeds.ReflectsFeed(u, nil, fields...) {
			return store.ErrConflict
		}
		bases[id] = u
		p.merged += subs - 1
		if conflict {
			p.conflicts++
		}
		var address any = raw
		if state == "retired" {
			address = nil
		}
		p.feeds = append(p.feeds, []any{id, u.Host, feeds.Digest(raw), address, interval, format, revision,
			last, success, next, retry, attempts, failures, code, blocked, etag, modified, summary})
		p.subscriptions = append(p.subscriptions, []any{id, id, nil, name, state, revision, enabled, baseline})
		return nil
	})
}

var observationDigest = regexp.MustCompile(`^[0-9a-f]{64}$`)

func (p *feedPlan) readObservations(ctx context.Context, db *sql.DB) error {
	// У feed_keys нет индекса по identity_digest. Объединяем два упорядоченных потока:
	// сначала наблюдение (NULL), за ним один или несколько ключей той же публикации.
	var prevID int64
	var prevDigest string
	var needsKey bool
	err := each(ctx, db, `SELECT DISTINCT feed_id,identity_digest,NULL AS item_key FROM subscription_seen JOIN subscriptions USING(subscription_id)
		UNION ALL SELECT feed_id,identity_digest,item_key FROM feed_keys
		ORDER BY feed_id,identity_digest,item_key`, func(rows *sql.Rows) error {
		var id int64
		var digest string
		var key sql.NullString
		if err := rows.Scan(&id, &digest, &key); err != nil {
			return err
		}
		if !key.Valid {
			if needsKey || !observationDigest.MatchString(digest) {
				return store.ErrConflict
			}
			p.seen = append(p.seen, []any{id, digest})
			prevID, prevDigest, needsKey = id, digest, true
			return nil
		}
		prefix, value, _ := strings.Cut(key.String, ":")
		if id != prevID || digest != prevDigest || value == "" || !validPGText(key.String) ||
			(prefix != "guid" && prefix != "id" && key.String != "link:"+digest) {
			return store.ErrConflict
		}
		p.keys = append(p.keys, []any{id, feeds.Digest(key.String), digest})
		needsKey = false
		return nil
	})
	if err == nil && needsKey {
		return store.ErrConflict
	}
	return err
}

func (p *feedPlan) readDiscoveries(ctx context.Context, db *sql.DB, bases map[int64]*url.URL) error {
	var missing bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM articles a JOIN discoveries d
		ON d.identity='article:'||a.adapter||':'||a.external_key WHERE d.article_id IS NOT a.id)`).Scan(&missing); err != nil {
		return err
	}
	if missing {
		return store.ErrConflict
	}
	var prevID int64
	genericKeys := make(map[string]bool)
	return each(ctx, db, `SELECT d.discovery_id,d.identity,d.url,d.title,d.author,d.published_at,d.first_seen_at,d.last_seen_at,d.decision,d.article_id,
		o.feed_id,min(o.first_seen_at),max(o.last_seen_at),min(k.identity_digest),max(k.identity_digest),
		count(x.subscription_id)=count(*) AND min(o.first_seen_at<=o.last_seen_at),a.url IS d.url
		FROM discoveries d LEFT JOIN articles a ON a.id=d.article_id
		LEFT JOIN discovery_origins o USING(discovery_id) LEFT JOIN feed_keys k USING(feed_id,item_key)
		LEFT JOIN subscription_seen x ON x.subscription_id=o.subscription_id AND x.identity_digest=k.identity_digest
		GROUP BY d.discovery_id,o.feed_id ORDER BY d.discovery_id,o.feed_id`, func(rows *sql.Rows) error {
		var id, first, last, feed, from, to int64
		var identity, raw, title, author, decision, low, high string
		var published, article sql.NullString
		var seen, sameURL bool
		if err := rows.Scan(&id, &identity, &raw, &title, &author, &published, &first, &last, &decision, &article, &feed, &from, &to, &low, &high, &seen, &sameURL); err != nil {
			return err
		}
		digest := feeds.Digest(identity)
		if !seen || low != digest || high != digest || first > last || bases[feed] == nil {
			return store.ErrConflict
		}
		link, err := httpclient.ValidateURL(raw)
		if err != nil || link.String() != raw || !validPGText(title, author) || feeds.ReflectsFeed(bases[feed], link, title, author, published.String) {
			return store.ErrInvalid
		}
		if id != prevID {
			a, err := source.Resolve(raw)
			if err == nil {
				key := store.ArticleIdentity(a)
				legacy := !article.Valid && store.LegacyDiscovery(a, identity, raw)
				if !legacy && identity != key || article.Valid && article.String != string(a.ArticleID()) {
					return store.ErrConflict
				}
				if a.IsGeneric() {
					// Одновременные url: и article: нельзя объединить без потери истории.
					if genericKeys[key] || raw != a.URL || article.Valid && !sameURL {
						return store.ErrConflict
					}
					genericKeys[key] = true
				}
			} else if !errors.Is(err, source.ErrUnsupported) || identity != "url:"+raw || article.Valid {
				return store.ErrConflict
			}
			if published.Valid {
				if _, err := time.Parse(time.RFC3339, published.String); err != nil {
					return store.ErrInvalid
				}
			}
			var articleID any
			if article.Valid {
				articleID = article.String
			}
			p.finds = append(p.finds, []any{id, identity, digest, raw, title, author, published, first, last, decision, articleID})
			prevID = id
		}
		p.links = append(p.links, []any{id, feed, feed, from, to})
		return nil
	})
}

func (p feedPlan) insert(ctx context.Context, tx pgx.Tx) error {
	for _, table := range []struct {
		name, columns string
		rows          [][]any
	}{
		{"feeds", "feed_id host url_digest url interval_minutes format revision last_attempt_at last_success_at next_poll_at retry_at attempts error_count error_code blocked_reason etag last_modified summary", p.feeds},
		{"subscriptions", "subscription_id feed_id source_id name state revision enabled_at baseline_at", p.subscriptions},
		{"feed_seen", "feed_id identity_digest", p.seen},
		{"feed_keys", "feed_id item_key_digest identity_digest", p.keys},
		{"discoveries", "discovery_id identity identity_digest url title author published_at first_seen_at last_seen_at decision article_id", p.finds},
		{"discovery_origins", "discovery_id subscription_id feed_id first_seen_at last_seen_at", p.links},
	} {
		n, err := tx.CopyFrom(ctx, pgx.Identifier{"public", table.name}, strings.Fields(table.columns), pgx.CopyFromRows(table.rows))
		if err != nil || n != int64(len(table.rows)) {
			return errors.New("не удалось перенести подписки, наблюдения и находки")
		}
	}
	tag, err := tx.Exec(ctx, `INSERT INTO public.subscription_seen(subscription_id,feed_id,identity_digest)
		SELECT feed_id,feed_id,identity_digest FROM public.feed_seen`)
	if err != nil || tag.RowsAffected() != int64(len(p.seen)) {
		return errors.New("не удалось перенести наблюдения подписок")
	}
	return nil
}
