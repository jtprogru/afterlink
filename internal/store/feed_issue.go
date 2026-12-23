package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/jtprogru/afterlink/internal/source"
)

type FeedCandidate struct {
	Key, Identity, Digest, URL string
	Address                    source.Address
	Meta                       source.Metadata
	Matches                    []FeedScope
}

type FeedIssue struct {
	Format, ETag, Modified string
	Candidates             []FeedCandidate
	Read, Invalid, Outside int
}

type feedCounts struct{ duplicates, baseline, old, added, library, links int }

func (s *Store) AcceptFeed(ctx context.Context, f FeedLease, clock func() time.Time, issue FeedIssue) (string, int64, error) {
	// An undated alias cannot make an older publication new just by appearing first.
	earliest := make(map[string]int64)
	for _, item := range issue.Candidates {
		if item.Meta.PublishedAt == "" {
			continue
		}
		date, err := time.Parse(time.RFC3339, item.Meta.PublishedAt)
		if err != nil {
			return "", 0, ErrInvalid
		}
		if old, ok := earliest[item.Identity]; !ok || date.UnixMilli() < old {
			earliest[item.Identity] = date.UnixMilli()
		}
	}
	var summary string
	var next int64
	err := s.Write(ctx, func(tx *sql.Tx) error {
		now := clock().UnixMilli()
		if err := f.update(ctx, tx, now, `lease_until=lease_until`); err != nil {
			return err
		}
		var activated int64
		if issue.Format != "" {
			var counts feedCounts
			for _, item := range issue.Candidates {
				if err := counts.observe(ctx, tx, f.ID, item, earliest, now); err != nil {
					return err
				}
			}
			result, err := tx.ExecContext(ctx, `UPDATE subscriptions SET baseline_at=?,state='active' WHERE feed_id=? AND state='priming'`, now, f.ID)
			if err != nil {
				return err
			}
			if activated, err = result.RowsAffected(); err != nil {
				return err
			}
			summary = fmt.Sprintf("Записей: %d; повторы: %d; неверные: %d; вне области: %d; граница: %d; старые: %d; новые: %d; в библиотеке: %d; связи: %d", issue.Read, counts.duplicates, issue.Invalid, issue.Outside, counts.baseline, counts.old, counts.added, counts.library, counts.links)
		} else {
			summary = "304: без изменений"
		}
		now = clock().UnixMilli()
		next = now + f.Interval
		return f.update(ctx, tx, now, `lease_token=NULL,lease_until=NULL,format=coalesce(nullif(?,''),format),etag=nullif(?,''),last_modified=nullif(?,''),
   last_success_at=?,next_poll_at=?,retry_at=NULL,error_count=0,error_code=NULL,attempts=0,summary=?,revision=revision+?`, issue.Format, issue.ETag, issue.Modified, now, next, summary, activated > 0)
	})
	return summary, next, err
}

func (c *feedCounts) observe(ctx context.Context, tx *sql.Tx, feedID int64, item FeedCandidate, earliest map[string]int64, now int64) error {
	if err := sourceChanged(tx.ExecContext(ctx, `INSERT INTO feed_keys VALUES(?,?,?) ON CONFLICT(feed_id,item_key) DO UPDATE SET identity_digest=excluded.identity_digest WHERE identity_digest=excluded.identity_digest`, feedID, item.Key, item.Digest)); err != nil {
		return err
	}
	var deliver []int64
	var baseline, old, fresh bool
	for _, sub := range item.Matches {
		result, err := tx.ExecContext(ctx, `INSERT INTO subscription_seen VALUES(?,?) ON CONFLICT DO NOTHING`, sub.ID, item.Digest)
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if sub.Priming {
			baseline = true
			continue
		}
		if n == 0 {
			// A previous baseline is not permission to deliver a later copy from this subscription.
			var sent bool
			err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM discovery_origins o JOIN discoveries d USING(discovery_id) WHERE d.identity=? AND o.subscription_id=?)`, item.Identity, sub.ID).Scan(&sent)
			if err != nil {
				return err
			}
			if !sent {
				continue
			}
		} else if published, known := earliest[item.Identity]; known && published < sub.EnabledAt {
			old = true
			continue
		} else {
			fresh = true
		}
		deliver = append(deliver, sub.ID)
	}
	if baseline {
		c.baseline++
	}
	if old {
		c.old++
	}
	if !baseline && !old && !fresh {
		c.duplicates++
	}
	if len(deliver) == 0 {
		return nil
	}
	var articleID sql.NullString
	if item.Address.Adapter != "" {
		a := item.Address
		id := a.ArticleID()
		var valid bool
		err := tx.QueryRowContext(ctx, `SELECT id,id=? AND adapter=? AND external_key=? FROM articles WHERE id=? OR (adapter=? AND external_key=?)`, id, a.Adapter, a.ExternalKey, id, a.Adapter, a.ExternalKey).Scan(&articleID, &valid)
		if err == nil && !valid {
			return ErrConflict
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
	}
	var id int64
	err := tx.QueryRowContext(ctx, `INSERT INTO discoveries(identity,url,title,author,published_at,first_seen_at,last_seen_at,article_id) VALUES(?,?,?,?,nullif(?,''),?,?,?) ON CONFLICT(identity) DO NOTHING RETURNING discovery_id`, item.Identity, item.URL, item.Meta.Title, item.Meta.Author, item.Meta.PublishedAt, now, now, articleID).Scan(&id)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		err = tx.QueryRowContext(ctx, `UPDATE discoveries SET last_seen_at=max(last_seen_at,?),title=CASE WHEN title='' THEN ? ELSE title END,author=CASE WHEN author='' THEN ? ELSE author END,
  published_at=coalesce(published_at,nullif(?,'')),article_id=? WHERE identity=? AND (article_id IS NULL OR article_id=?) RETURNING discovery_id`, now, item.Meta.Title, item.Meta.Author, item.Meta.PublishedAt, articleID, item.Identity, articleID).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrConflict
		}
		if err != nil {
			return err
		}
		if fresh {
			c.duplicates++
		}
	case err != nil:
		return err
	case articleID.Valid:
		c.library++
	default:
		c.added++
	}
	for _, subID := range deliver {
		result, err := tx.ExecContext(ctx, `INSERT INTO discovery_origins VALUES(?,?,?,?,?,?) ON CONFLICT DO NOTHING`, id, subID, feedID, item.Key, now, now)
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if n == 1 {
			c.links++
			continue
		}
		if _, err := tx.ExecContext(ctx, `UPDATE discovery_origins SET last_seen_at=max(last_seen_at,?) WHERE discovery_id=? AND subscription_id=? AND item_key=?`, now, id, subID, item.Key); err != nil {
			return err
		}
	}
	return nil
}
