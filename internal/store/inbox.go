package store

import (
	"context"
	"database/sql"
	"strings"

	"github.com/jtprogru/afterlink/internal/source"
)

func (s *Store) DecideDiscovery(ctx context.Context, id int64, expected, action string, now int64) error {
	if expected != "new" && expected != "skipped" {
		return ErrInvalid
	}
	var next string
	switch {
	case action == "save":
		next = "saved"
	case action == "skip" && expected == "new":
		next = "skipped"
	case action == "restore" && expected == "skipped":
		next = "new"
	default:
		return ErrInvalid
	}
	return s.Write(ctx, func(tx *sql.Tx) error {
		var current, identity, raw string
		var article sql.NullString
		var meta source.Metadata
		err := tx.QueryRowContext(ctx, `SELECT decision,identity,url,article_id,title,author,coalesce(published_at,'') FROM discoveries WHERE discovery_id=?`, id).Scan(&current, &identity, &raw, &article, &meta.Title, &meta.Author, &meta.PublishedAt)
		if err != nil {
			return err
		}
		if current != expected && current != next {
			return ErrConflict
		}
		if action == "save" {
			addr, err := source.Resolve(raw)
			if err != nil {
				return ErrInvalid
			}
			if ArticleIdentity(addr) != identity || article.Valid && article.String != string(addr.ArticleID()) {
				return ErrConflict
			}
			if _, _, err := AddArticleTx(ctx, tx, addr, "inbox", meta, now); err != nil {
				return err
			}
			if article.Valid {
				return nil
			}
		} else if article.Valid {
			return ErrConflict
		}
		if current == next {
			return nil
		}
		return sourceChanged(tx.ExecContext(ctx, `UPDATE discoveries SET decision=? WHERE discovery_id=? AND decision=?`, next, id, expected))
	})
}

type InboxFilter struct {
	Query, State, Sort string
	SubscriptionID     int64
	Page               int
}

type Discovery struct {
	ID, FirstSeen, LastSeen                            int64
	URL, Title, Author, PublishedAt, Decision, Origins string
	ArticleID                                          source.ArticleID
	Supported, Local                                   bool
}

type InboxPage struct {
	Items         []Discovery
	Subscriptions []LibrarySubscription
	Page          int
	More          bool
}

func (s *Store) Inbox(ctx context.Context, filter InboxFilter) (InboxPage, error) {
	var page InboxPage
	where := map[string]string{"all": "1", "new": "d.article_id IS NULL AND d.decision='new'", "skipped": "d.article_id IS NULL AND d.decision='skipped'", "saved": "d.article_id IS NOT NULL"}[filter.State]
	order := map[string]string{"seen": "d.first_seen_at DESC", "published": "julianday(d.published_at) DESC NULLS LAST", "source": "origins.name,origins.source_id"}[filter.Sort]
	if where == "" || order == "" || filter.Page < 1 {
		return page, ErrInvalid
	}
	subs, err := s.DB.QueryContext(ctx, `SELECT subscription_id,name FROM subscriptions JOIN sources USING(source_id) ORDER BY name,subscription_id`)
	if err != nil {
		return page, err
	}
	defer closeRows(subs)
	for subs.Next() {
		var sub LibrarySubscription
		if err := subs.Scan(&sub.ID, &sub.Name); err != nil {
			return page, err
		}
		page.Subscriptions = append(page.Subscriptions, sub)
	}
	if err := subs.Err(); err != nil {
		return page, err
	}
	var args []any
	if filter.SubscriptionID != 0 {
		where += ` AND EXISTS (SELECT 1 FROM discovery_origins o WHERE o.discovery_id=d.discovery_id AND o.subscription_id=?)`
		args = append(args, filter.SubscriptionID)
	}
	rows, err := s.DB.QueryContext(ctx, `WITH names AS (
  SELECT DISTINCT discovery_id,source_id,name FROM discovery_origins JOIN subscriptions USING(subscription_id) JOIN sources USING(source_id)),
 origins AS (SELECT discovery_id,min(name) name,json_extract(json_group_array(source_id ORDER BY name,source_id),'$[0]') source_id,group_concat(name,', ' ORDER BY name,source_id) labels FROM names GROUP BY discovery_id)
 SELECT d.discovery_id,d.url,d.title,d.author,coalesce(d.published_at,''),d.first_seen_at,d.last_seen_at,d.decision,coalesce(d.article_id,''),
 d.identity LIKE 'article:%',coalesce(a.status IN ('html','saved'),0),origins.labels
 FROM discoveries d JOIN origins USING(discovery_id) LEFT JOIN articles a ON a.id=d.article_id
 WHERE `+where+` ORDER BY `+order+`,d.discovery_id DESC`, args...)
	if err != nil {
		return page, err
	}
	defer closeRows(rows)
	// Filter Unicode in Go (SQLite lower() is ASCII only); keep at most one page even for a stale offset.
	const size = 20
	q := strings.ToLower(filter.Query)
	page.Page = 1
	for rows.Next() {
		var d Discovery
		if err := rows.Scan(&d.ID, &d.URL, &d.Title, &d.Author, &d.PublishedAt, &d.FirstSeen, &d.LastSeen, &d.Decision, &d.ArticleID, &d.Supported, &d.Local, &d.Origins); err != nil {
			return page, err
		}
		if q != "" && !strings.Contains(strings.ToLower(d.Title), q) && !strings.Contains(strings.ToLower(d.Author), q) {
			continue
		}
		if len(page.Items) == size {
			if page.Page == filter.Page {
				page.More = true
				if err := rows.Close(); err != nil {
					return page, err
				}
				break
			}
			page.Items = page.Items[:0]
			page.Page++
		}
		page.Items = append(page.Items, d)
	}
	return page, rows.Err()
}
