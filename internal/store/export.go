package store

import (
	"bufio"
	"context"
	"io"
	"unicode/utf8"

	"github.com/jtprogru/afterlink/internal/source"
)

func (s *Store) ExportArticles(ctx context.Context, w io.Writer) (int, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id,adapter,external_key,url FROM articles ORDER BY seq`)
	if err != nil {
		return 0, err
	}
	defer closeRows(rows)
	return ExportArticleRows(rows, w)
}

// ExportArticleRows читает id, adapter, external_key и url по seq. Строки закрывает вызывающий.
func ExportArticleRows(rows interface {
	Next() bool
	Scan(...any) error
	Err() error
}, w io.Writer) (int, error) {
	out := bufio.NewWriter(w)
	n := 0
	for rows.Next() {
		var id source.ArticleID
		var addr source.Address
		if err := rows.Scan(&id, &addr.Adapter, &addr.ExternalKey, &addr.URL); err != nil {
			return 0, err
		}
		if !validCardAddress(id, addr) {
			return 0, ErrConflict
		}
		if _, err := out.WriteString(addr.URL + "\n"); err != nil {
			return 0, err
		}
		n++
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	return n, out.Flush()
}

type ExportFeed struct {
	ID              int64                `json:"id"`
	URL             string               `json:"url"`
	IntervalMinutes int                  `json:"interval_minutes"`
	Format          *string              `json:"format"`
	Blocked         bool                 `json:"blocked"`
	Subscriptions   []ExportSubscription `json:"subscriptions"`
}

type ExportSubscription struct {
	ID       int64  `json:"id"`
	SourceID int64  `json:"source_id"`
	Name     string `json:"name"`
	State    string `json:"state"`
}

func (s *Store) ExportFeeds(ctx context.Context) ([]ExportFeed, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT f.feed_id,f.url,f.interval_minutes,f.format,f.blocked_reason IS NOT NULL,
		coalesce(u.subscription_id,0),coalesce(u.source_id,0),coalesce(s.name,''),coalesce(u.state,'')
		FROM feeds f LEFT JOIN subscriptions u USING(feed_id) LEFT JOIN sources s USING(source_id)
		ORDER BY f.feed_id,u.subscription_id`)
	if err != nil {
		return nil, err
	}
	defer closeRows(rows)
	feeds := []ExportFeed{}
	for rows.Next() {
		var f ExportFeed
		var sub ExportSubscription
		if err := rows.Scan(&f.ID, &f.URL, &f.IntervalMinutes, &f.Format, &f.Blocked,
			&sub.ID, &sub.SourceID, &sub.Name, &sub.State); err != nil {
			return nil, err
		}
		if !utf8.ValidString(sub.Name) {
			return nil, ErrInvalid
		}
		if len(feeds) == 0 || feeds[len(feeds)-1].ID != f.ID {
			f.Subscriptions = []ExportSubscription{}
			feeds = append(feeds, f)
		}
		if sub.ID != 0 {
			last := &feeds[len(feeds)-1]
			last.Subscriptions = append(last.Subscriptions, sub)
		}
	}
	return feeds, rows.Err()
}
