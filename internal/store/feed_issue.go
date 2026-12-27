package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"strings"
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

// FeedSummary — итог принятого выпуска. Счётчики Outside и Baseline применимы только к подпискам на раздел.
type FeedSummary struct {
	NotModified, Scoped                                     bool
	Read, Duplicates, Invalid, UnsupportedBase, Unsupported int
	Outside, Baseline, Old, Added, Library, Links           int
}

func (i FeedIssue) Summary() FeedSummary {
	return FeedSummary{NotModified: i.Format == "", Read: i.Read, Invalid: i.Invalid, UnsupportedBase: i.UnsupportedBase, Unsupported: i.Unsupported}
}

func (s FeedSummary) String() string {
	if s.NotModified {
		return "304: без изменений"
	}
	if s.Scoped {
		return fmt.Sprintf("Записей: %d; повторы: %d; неверные: %d; неподдерживаемая база: %d; вне области: %d; нет адаптера: %d; граница: %d; старые: %d; новые: %d; в библиотеке: %d; связи: %d", s.Read, s.Duplicates, s.Invalid, s.UnsupportedBase, s.Outside, s.Unsupported, s.Baseline, s.Old, s.Added, s.Library, s.Links)
	}
	return fmt.Sprintf("Записей: %d; повторы: %d; неверные: %d; неподдерживаемая база: %d; нет адаптера: %d; старые: %d; новые: %d; в библиотеке: %d; связи: %d", s.Read, s.Duplicates, s.Invalid, s.UnsupportedBase, s.Unsupported, s.Old, s.Added, s.Library, s.Links)
}

func identityDigest(identity string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(identity)))
}

// ValidateIdentity сверяет ключи выпуска до записи в любое из хранилищ.
func (item FeedCandidate) ValidateIdentity() error {
	if item.Digest != identityDigest(item.Identity) || item.Key == "" {
		return ErrInvalid
	}
	if strings.HasPrefix(item.Key, "link:") && item.Key != "link:"+item.Digest {
		return ErrConflict
	}
	a, err := source.Resolve(item.URL)
	if err != nil {
		if !errors.Is(err, source.ErrUnsupported) || item.Identity != "url:"+item.URL || item.Address != (source.Address{}) {
			return ErrInvalid
		}
	} else if a != item.Address || item.Identity != ArticleIdentity(a) || a.IsGeneric() && item.URL != a.URL {
		return ErrConflict
	}
	return nil
}

func (s *Store) AcceptFeed(ctx context.Context, f FeedLease, clock func() time.Time, issue FeedIssue) (FeedSummary, int64, error) {
	// An undated alias cannot make an older publication new just by appearing first.
	earliest := make(map[string]int64)
	for _, item := range issue.Candidates {
		if err := item.ValidateIdentity(); err != nil {
			return FeedSummary{}, 0, err
		}
		if item.Meta.PublishedAt == "" {
			continue
		}
		date, err := time.Parse(time.RFC3339, item.Meta.PublishedAt)
		if err != nil {
			return FeedSummary{}, 0, ErrInvalid
		}
		if old, ok := earliest[item.Identity]; !ok || date.UnixMilli() < old {
			earliest[item.Identity] = date.UnixMilli()
		}
	}
	summary := issue.Summary()
	summary.Scoped, summary.Outside = true, issue.Outside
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
			for _, item := range issue.Candidates {
				if err := summary.observe(ctx, tx, f.ID, item, earliest, now); err != nil {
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
		}
		now = clock().UnixMilli()
		next = now + f.Interval
		return f.update(ctx, tx, now, `lease_token=NULL,lease_until=NULL,format=coalesce(nullif(?,''),format),etag=nullif(?,''),last_modified=nullif(?,''),
   last_success_at=?,next_poll_at=?,retry_at=NULL,error_count=0,error_code=NULL,attempts=0,summary=?,revision=revision+?`, issue.Format, issue.ETag, issue.Modified, now, next, summary.String(), activated > 0)
	})
	if err != nil {
		return FeedSummary{}, 0, err
	}
	return summary, next, nil
}

func adoptLegacyDiscovery(ctx context.Context, tx *sql.Tx, a source.Address, raw string) error {
	keys := LegacyKeys(a, raw)
	if keys == nil {
		return nil
	}
	identity := ArticleIdentity(a)
	var rows *sql.Rows
	var err error
	if a.IsGeneric() {
		rows, err = tx.QueryContext(ctx, `SELECT identity,url,coalesce(article_id,'') FROM discoveries
			WHERE identity=? OR identity=? OR article_id=?`, "url:"+a.URL, identity, a.ArticleID())
	} else {
		// У Reddit один ID допускает разные пути. У остальных ключ — путь, в том числе с буквами в виде %XX.
		host := "url:https://" + a.Adapter + "/"
		prefix := host + a.ExternalKey
		if a.Adapter == "www.reddit.com" {
			prefix = host
		}
		rows, err = tx.QueryContext(ctx, `SELECT identity,url,coalesce(article_id,'') FROM discoveries
			WHERE identity GLOB ? OR identity GLOB ?`, prefix+"*", host+"*%*")
	}
	if err != nil {
		return err
	}
	defer closeRows(rows)
	var legacy string
	for rows.Next() {
		var key string
		var d Discovery
		if err := rows.Scan(&key, &d.URL, &d.ArticleID); err != nil {
			return err
		}
		if !a.IsGeneric() {
			addr, err := source.Resolve(d.URL)
			if err != nil || addr.Adapter != a.Adapter || addr.ExternalKey != a.ExternalKey {
				continue
			}
			maps.Copy(keys, LegacyKeys(addr, d.URL))
		}
		if !d.matchesIdentity(a, key) || key != identity && legacy != "" {
			return ErrConflict
		}
		if key != identity {
			legacy = key
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if legacy != "" {
		if err := sourceChanged(tx.ExecContext(ctx, `UPDATE OR IGNORE discoveries SET identity=? WHERE identity=? AND article_id IS NULL`, identity, legacy)); err != nil {
			return err
		}
	}
	digest := identityDigest(identity)
	for key := range keys {
		old := identityDigest(key)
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
		var conflict bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM feed_keys WHERE feed_id IN (SELECT feed_id FROM feeds)
			AND ((item_key='link:'||?1 AND identity_digest<>?1) OR (item_key='link:'||?2 AND identity_digest<>?2)))`, old, digest).Scan(&conflict); err != nil {
			return err
		}
		if conflict {
			return ErrConflict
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

func (c *FeedSummary) observe(ctx context.Context, tx *sql.Tx, feedID int64, item FeedCandidate, earliest map[string]int64, now int64) error {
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
		c.Baseline++
	}
	if old {
		c.Old++
	}
	if !baseline && !old && !fresh {
		c.Duplicates++
	}
	var articleID sql.NullString
	if item.Address.Adapter != "" && (len(deliver) != 0 || item.Address.IsGeneric()) {
		a := item.Address
		id := a.ArticleID()
		var valid bool
		err := tx.QueryRowContext(ctx, `SELECT id,id=?1 AND adapter=?2 AND external_key=?3 AND (NOT ?4 OR url=?5)
			FROM articles WHERE id=?1 OR (adapter=?2 AND external_key=?3)`, id, a.Adapter, a.ExternalKey, a.IsGeneric(), a.URL).Scan(&articleID, &valid)
		if err == nil && !valid {
			return ErrConflict
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
	}
	if len(deliver) == 0 {
		return nil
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
			c.Duplicates++
		}
	case err != nil:
		return err
	case articleID.Valid:
		c.Library++
	default:
		c.Added++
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
		c.Links++
	}
	return nil
}
