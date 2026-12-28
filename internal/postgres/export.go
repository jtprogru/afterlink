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

type exportSection struct {
	exportFeed
	FeedID     int64  `json:"feed_id"`
	SourceID   int64  `json:"source_id"`
	SourceHost string `json:"source_host"`
	PathPrefix string `json:"path_prefix"`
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
		Version  int             `json:"version"`
		Feeds    []exportFeed    `json:"feeds"`
		Retired  []exportFeed    `json:"retired"`
		Sections []exportSection `json:"sections,omitempty"`
	}{Version: 2, Feeds: []exportFeed{}, Retired: []exportFeed{}}
	err = l.readSnapshot(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT f.feed_id,s.subscription_id,coalesce(s.source_id,0),coalesce(src.name,s.name),
			CASE WHEN s.state!='retired' THEN f.url END,f.interval_minutes,f.format,s.state,f.blocked_reason IS NOT NULL,
			f.host,f.url_digest,coalesce(src.host,''),coalesce(src.path_prefix,'')
			FROM public.feeds f JOIN public.subscriptions s USING(feed_id) LEFT JOIN public.sources src USING(source_id)
			ORDER BY s.source_id IS NOT NULL,CASE WHEN s.source_id IS NULL THEN f.feed_id ELSE s.subscription_id END`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var section exportSection
			f := &section.exportFeed
			var host, digest string
			if err := rows.Scan(&section.FeedID, &f.ID, &section.SourceID, &f.Name, &f.URL, &f.IntervalMinutes, &f.Format, &f.State, &f.Blocked, &host, &digest, &section.SourceHost, &section.PathPrefix); err != nil {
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
			}
			if section.SourceID != 0 {
				doc.Sections = append(doc.Sections, section)
				continue
			}
			f.ID = section.FeedID
			if f.State == "retired" {
				doc.Retired = append(doc.Retired, *f)
			} else {
				doc.Feeds = append(doc.Feeds, *f)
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
	return len(doc.Feeds) + len(doc.Retired) + len(doc.Sections), unknown, nil
}
