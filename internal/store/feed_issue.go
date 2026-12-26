package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"maps"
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
	ImportCurrent                bool // Явный импорт выпуска прямой подписки, включая ранее замеченные ссылки.
	Format, ETag, Modified       string
	Candidates                   []FeedCandidate
	Read, Invalid, Outside       int
	Unsupported, UnsupportedBase int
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
			// Псевдоним со старой границы может идти после канонической ссылки с тем же GUID.
			for _, item := range issue.Candidates {
				if err := adoptLegacyDiscovery(ctx, tx, item.Address, item.URL); err != nil {
					return err
				}
			}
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
			summary = fmt.Sprintf("Записей: %d; повторы: %d; неверные: %d; неподдерживаемая база: %d; вне области: %d; нет адаптера: %d; граница: %d; старые: %d; новые: %d; в библиотеке: %d; связи: %d", issue.Read, counts.duplicates, issue.Invalid, issue.UnsupportedBase, issue.Outside, issue.Unsupported, counts.baseline, counts.old, counts.added, counts.library, counts.links)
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

func adoptLegacyDiscovery(ctx context.Context, tx *sql.Tx, a source.Address, raw string) error {
	keys := LegacyKeys(a, raw)
	if keys == nil {
		return nil
	}
	if resolved, err := source.Resolve(raw); err != nil || resolved != a {
		return ErrConflict
	}
	// У Reddit один ID допускает разные пути. У остальных ключ — путь, в том числе с буквами в виде %XX.
	host := "url:https://" + a.Adapter + "/"
	prefix := host + a.ExternalKey
	if a.Adapter == "www.reddit.com" {
		prefix = host
	}
	rows, err := tx.QueryContext(ctx, `SELECT identity,url FROM discoveries
		WHERE identity GLOB ? OR identity GLOB ?`, prefix+"*", host+"*%*")
	if err != nil {
		return err
	}
	defer closeRows(rows)
	var legacy string
	for rows.Next() {
		var key, link string
		if err := rows.Scan(&key, &link); err != nil {
			return err
		}
		addr, err := source.Resolve(link)
		if err != nil || addr.Adapter != a.Adapter || addr.ExternalKey != a.ExternalKey {
			continue
		}
		if legacy != "" || !LegacyDiscovery(a, key, link) {
			return ErrConflict
		}
		legacy = key
		maps.Copy(keys, LegacyKeys(addr, link))
	}
	if err := rows.Err(); err != nil {
		return err
	}
	identity := ArticleIdentity(a)
	if legacy != "" {
		if err := sourceChanged(tx.ExecContext(ctx, `UPDATE OR IGNORE discoveries SET identity=? WHERE identity=? AND article_id IS NULL`, identity, legacy)); err != nil {
			return err
		}
	}
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(identity)))
	for key := range keys {
		old := fmt.Sprintf("%x", sha256.Sum256([]byte(key)))
		// Поиск по обеим частям первичного ключа вместо обхода всей истории.
		result, err := tx.ExecContext(ctx, `UPDATE OR REPLACE subscription_seen SET identity_digest=?
			WHERE identity_digest=? AND subscription_id IN (SELECT subscription_id FROM subscriptions)`, digest, old)
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			continue
		}
		// link: содержит сам отпечаток. Перевязываем происхождение до удаления старого ключа.
		if _, err := tx.ExecContext(ctx, `INSERT INTO feed_keys SELECT feed_id,'link:'||?2,?2 FROM feed_keys
			WHERE item_key='link:'||?1 AND identity_digest=?1 ON CONFLICT DO NOTHING;
			UPDATE discovery_origins SET item_key='link:'||?2 WHERE item_key='link:'||?1
				AND discovery_id=(SELECT discovery_id FROM discoveries WHERE identity=?3);
			DELETE FROM feed_keys WHERE item_key='link:'||?1 AND identity_digest=?1;
			UPDATE feed_keys SET identity_digest=?2 WHERE identity_digest=?1`, old, digest, identity); err != nil {
			return err
		}
	}
	return nil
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
		// Смена GUID добавляет ключ издателя, но не новое происхождение.
		result, err := tx.ExecContext(ctx, `UPDATE discovery_origins SET last_seen_at=max(last_seen_at,?) WHERE discovery_id=? AND subscription_id=?`, now, id, subID)
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if n > 0 {
			continue
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO discovery_origins VALUES(?,?,?,?,?,?)`, id, subID, feedID, item.Key, now, now); err != nil {
			return err
		}
		c.links++
	}
	return nil
}
