package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/jtprogru/afterlink/internal/source"
)

// ArticleIdentity uses a typed key distinct from an unsupported URL in the inbox.
func ArticleIdentity(a source.Address) string {
	return "article:" + a.Adapter + ":" + a.ExternalKey
}

// LegacyDomains — площадки, на которых до появления адаптера находки получали ключ url:.
func LegacyDomains() []string {
	return []string{"www.toptal.com", "stackabuse.com", "www.atlassian.com", "www.reddit.com"}
}

// LegacyDiscovery проверяет прежний ключ находки после успешного source.Resolve(raw).
func LegacyDiscovery(a source.Address, identity, raw string) bool {
	if a.IsGeneric() {
		return raw == a.URL && identity == "url:"+a.URL
	}
	return slices.Contains(LegacyDomains(), a.Adapter) && identity == "url:"+raw
}

// LegacyKeys восстанавливает ключи начальной границы, где остался только отпечаток.
func LegacyKeys(a source.Address, raw string) map[string]bool {
	if a.IsGeneric() {
		if raw != a.URL {
			return nil
		}
		return map[string]bool{"url:" + raw: true}
	}
	if !slices.Contains(LegacyDomains(), a.Adapter) {
		return nil
	}
	base := "url:" + strings.TrimSuffix(a.URL, "/")
	return map[string]bool{base: true, base + "/": true, "url:" + raw: true}
}

// AddArticle saves a single manually chosen address without enqueuing work.
func (s *Store) AddArticle(ctx context.Context, addr source.Address, now int64) (source.ArticleID, bool, error) {
	results, err := s.AddArticles(ctx, []source.Address{addr}, now)
	if err != nil {
		return "", false, err
	}
	return results[0].ID, results[0].Inserted, nil
}

// ArticleAddition identifies the saved article and whether it was new.
type ArticleAddition struct {
	ID       source.ArticleID
	Inserted bool
}

// AddArticles saves manual additions in input order in one transaction.
func (s *Store) AddArticles(ctx context.Context, addresses []source.Address, now int64) ([]ArticleAddition, error) {
	results := make([]ArticleAddition, len(addresses))
	err := s.Write(ctx, func(tx *sql.Tx) error {
		for i, addr := range addresses {
			id, inserted, err := AddArticleTx(ctx, tx, addr, "manual", source.Metadata{}, now)
			if err != nil {
				return err
			}
			results[i] = ArticleAddition{ID: id, Inserted: inserted}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return results, nil
}

// AddArticleTx joins both directions of a discovery/article race in the caller's write transaction.
func AddArticleTx(ctx context.Context, tx *sql.Tx, addr source.Address, origin string, meta source.Metadata, now int64) (source.ArticleID, bool, error) {
	checked, err := source.Resolve(addr.URL)
	if err != nil || checked != addr {
		return "", false, ErrConflict
	}
	if origin != "manual" && origin != "inbox" {
		return "", false, ErrInvalid
	}
	id := addr.ArticleID()
	var existing source.Address
	var existingID source.ArticleID
	err = tx.QueryRowContext(ctx, `SELECT id,adapter,external_key,url FROM articles WHERE id=? OR (adapter=? AND external_key=?)`, id, addr.Adapter, addr.ExternalKey).Scan(&existingID, &existing.Adapter, &existing.ExternalKey, &existing.URL)
	inserted := errors.Is(err, sql.ErrNoRows)
	switch {
	case inserted:
		for _, date := range []string{meta.PublishedAt, meta.ModifiedAt} {
			if date == "" {
				continue
			}
			if _, err := time.Parse(time.RFC3339, date); err != nil {
				return "", false, ErrInvalid
			}
		}
		hubs, err := json.Marshal(append([]string{}, meta.Hubs...))
		if err != nil {
			return "", false, err
		}
		labels, err := json.Marshal(append([]string{}, meta.Labels...))
		if err != nil {
			return "", false, err
		}
		err = tx.QueryRowContext(ctx, `INSERT INTO articles(id,adapter,external_key,url,seq,origin,created_at,updated_at,title,author,published_at,modified_at,hubs,labels,complexity)
 VALUES(?,?,?,?,(SELECT coalesce(max(seq),0)+1 FROM articles),?,?,?,?,?,nullif(?,''),nullif(?,''),?,?,?) RETURNING id`, id, addr.Adapter, addr.ExternalKey, addr.URL, origin, now, now, meta.Title, meta.Author, meta.PublishedAt, meta.ModifiedAt, string(hubs), string(labels), meta.Complexity).Scan(&existingID)
		if err != nil {
			return "", false, err
		}
	case err != nil:
		return "", false, err
	default:
		original, err := source.Resolve(existing.URL)
		if err != nil || original != existing || existingID != id || !addr.SameArticle(existing) {
			return "", false, ErrConflict
		}
	}
	if err := adoptLegacyDiscovery(ctx, tx, addr, addr.URL); err != nil {
		return "", false, err
	}
	var raw string
	var linked sql.NullString
	const lookup = `SELECT url,article_id FROM discoveries WHERE identity=?`
	identity := ArticleIdentity(addr)
	err = tx.QueryRowContext(ctx, lookup, identity).Scan(&raw, &linked)
	if errors.Is(err, sql.ErrNoRows) {
		return id, inserted, nil
	}
	if err != nil {
		return "", false, err
	}
	found, err := source.Resolve(raw)
	if err != nil || found.Adapter != addr.Adapter || found.ExternalKey != addr.ExternalKey ||
		addr.IsGeneric() && raw != addr.URL || linked.Valid && linked.String != string(id) {
		return "", false, ErrConflict
	}
	if !linked.Valid {
		var updated source.ArticleID
		if err := tx.QueryRowContext(ctx, `UPDATE discoveries SET article_id=? WHERE identity=? AND article_id IS NULL RETURNING article_id`, id, identity).Scan(&updated); err != nil {
			return "", false, err
		}
	}
	return id, inserted, nil
}
