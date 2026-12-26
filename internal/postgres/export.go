package postgres

import (
	"context"
	"encoding/json"
	"io"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jtprogru/afterlink/internal/feeds"
	"github.com/jtprogru/afterlink/internal/store"
)

func (l *Library) ExportArticles(ctx context.Context, w io.Writer) (int, error) {
	var n int
	err := l.readSnapshot(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT id,adapter,external_key,url FROM public.articles ORDER BY seq`)
		if err != nil {
			return err
		}
		defer rows.Close()
		n, err = store.ExportArticleRows(rows, w)
		return err
	})
	if err != nil {
		return 0, err
	}
	return n, nil
}

type exportFeed struct {
	ID              int64   `json:"id"`
	Name            string  `json:"name"`
	URL             *string `json:"url,omitempty"`
	Host            string  `json:"host,omitempty"`
	IntervalMinutes int     `json:"interval_minutes"`
	Format          *string `json:"format"`
	State           string  `json:"state"`
	Blocked         bool    `json:"blocked"`
}

func (f exportFeed) valid(host, digest string) bool {
	if !validFeedSettings(f.Name, f.IntervalMinutes) {
		return false
	}
	if f.State == "retired" {
		// После отписки адрес стёрт, сверить отпечаток с ним уже нельзя.
		u, err := feeds.NormalizeURL("https://" + host + "/")
		return f.URL == nil && err == nil && u.Host == host
	}
	if f.URL == nil {
		return false
	}
	u, err := feeds.NormalizeURL(*f.URL)
	return err == nil && u.String() == *f.URL && u.Host == host && feeds.Digest(*f.URL) == digest
}

func (l *Library) ExportFeeds(ctx context.Context, w io.Writer, format string) (written, unknown int, err error) {
	if format != "" && format != "rss" && format != "atom" {
		return 0, 0, store.ErrInvalid
	}
	doc := struct {
		Version int          `json:"version"`
		Feeds   []exportFeed `json:"feeds"`
		Retired []exportFeed `json:"retired"`
	}{2, []exportFeed{}, []exportFeed{}}
	err = l.readSnapshot(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT feed_id,name,url,interval_minutes,format,state,blocked_reason IS NOT NULL,host,url_digest
			FROM public.feeds ORDER BY feed_id`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var f exportFeed
			var host, digest string
			if err := rows.Scan(&f.ID, &f.Name, &f.URL, &f.IntervalMinutes, &f.Format, &f.State, &f.Blocked, &host, &digest); err != nil {
				return err
			}
			if !f.valid(host, digest) {
				return store.ErrConflict
			}
			if f.Format == nil {
				unknown++
			}
			if format != "" && (f.Format == nil || !strings.EqualFold(*f.Format, format)) {
				continue
			}
			if f.State == "retired" {
				f.Host = host
				doc.Retired = append(doc.Retired, f)
			} else {
				doc.Feeds = append(doc.Feeds, f)
			}
		}
		return rows.Err()
	})
	if err != nil {
		return 0, 0, err
	}
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(doc); err != nil {
		return 0, 0, err
	}
	return len(doc.Feeds) + len(doc.Retired), unknown, nil
}
