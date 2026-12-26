package store

import (
	"context"
	"database/sql"
	"encoding/json"

	"github.com/jtprogru/afterlink/internal/source"
)

type LibrarySubscription struct {
	ID   int64
	Name string
}

type LibraryRow struct {
	source.Metadata
	ID                              source.ArticleID
	Seq, HTMLID, MDID               int64
	Adapter, Origin, Status, Active string
	URL                             string
	Manual, Unavailable, HasError   bool
	MissingCopy                     bool
	Subscriptions                   []LibrarySubscription
}

type Library struct {
	Articles      []LibraryRow
	Subscriptions []LibrarySubscription
	Heartbeat     sql.NullInt64
}

// Library reads the projection, job states and discovery links in one snapshot.
func (s *Store) Library(ctx context.Context) (Library, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return Library{}, err
	}
	defer func() { _ = tx.Rollback() }()
	var l Library
	var count int
	if err = tx.QueryRowContext(ctx, `SELECT count(*),(SELECT heartbeat_at FROM worker_status WHERE id=1) FROM articles`).Scan(&count, &l.Heartbeat); err != nil {
		return Library{}, err
	}
	links := make(map[source.ArticleID][]LibrarySubscription)
	subs, err := tx.QueryContext(ctx, `SELECT DISTINCT s.subscription_id,n.name,d.article_id
 FROM subscriptions s JOIN sources n USING(source_id)
 LEFT JOIN discovery_origins o USING(subscription_id)
 LEFT JOIN discoveries d USING(discovery_id) ORDER BY n.name,s.subscription_id`)
	if err != nil {
		return Library{}, err
	}
	defer closeRows(subs)
	for subs.Next() {
		var sub LibrarySubscription
		var article sql.NullString
		if err = subs.Scan(&sub.ID, &sub.Name, &article); err != nil {
			return Library{}, err
		}
		if len(l.Subscriptions) == 0 || l.Subscriptions[len(l.Subscriptions)-1].ID != sub.ID {
			l.Subscriptions = append(l.Subscriptions, sub)
		}
		if article.Valid {
			id := source.ArticleID(article.String)
			links[id] = append(links[id], sub)
		}
	}
	if err = subs.Err(); err != nil {
		return Library{}, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT l.id,l.seq,l.adapter,l.origin,l.url,l.title,l.author,coalesce(l.published_at,''),l.hubs,l.labels,l.complexity,
 l.status,l.html_id,l.md_id,l.manual_pair,l.unavailable_since IS NOT NULL,l.has_error,
 CASE WHEN l.paused AND j.state!='running' THEN 'paused' ELSE coalesce(j.state,'') END
 FROM library l LEFT JOIN jobs j ON j.article_id=l.id AND j.state IN ('queued','running','retry_wait') ORDER BY l.seq DESC`)
	if err != nil {
		return Library{}, err
	}
	defer closeRows(rows)
	l.Articles = make([]LibraryRow, 0, count)
	for rows.Next() {
		l.Articles = append(l.Articles, LibraryRow{})
		a := &l.Articles[len(l.Articles)-1]
		var hubs, labels string
		if err = rows.Scan(&a.ID, &a.Seq, &a.Adapter, &a.Origin, &a.URL, &a.Title, &a.Author, &a.PublishedAt, &hubs, &labels, &a.Complexity, &a.Status, &a.HTMLID, &a.MDID, &a.Manual, &a.Unavailable, &a.HasError, &a.Active); err != nil {
			return Library{}, err
		}
		if hubs != "[]" {
			if err = json.Unmarshal([]byte(hubs), &a.Hubs); err != nil {
				return Library{}, err
			}
		}
		if labels != "[]" {
			if err = json.Unmarshal([]byte(labels), &a.Labels); err != nil {
				return Library{}, err
			}
		}
		a.Subscriptions = links[a.ID]
	}
	if err = rows.Err(); err != nil {
		return Library{}, err
	}
	return l, tx.Commit()
}
