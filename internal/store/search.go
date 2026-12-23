package store

import (
	"context"
	"fmt"
	"strings"

	"github.com/jtprogru/afterlink/internal/source"
	"golang.org/x/sys/unix"
)

// SearchBinding identifies the physical library, not the changing contents of its database.
func (s *Store) SearchBinding() (string, error) {
	root, err := openRoot(s.Dir, false)
	if err != nil {
		return "", err
	}
	defer func() { _ = root.Close() }()
	id, err := root.instanceID()
	if err != nil {
		return "", err
	}
	if id != s.InstanceID {
		return "", ErrConflict
	}
	var dir unix.Stat_t
	if err = unix.Fstat(int(root.Fd()), &dir); err != nil {
		return "", err
	}
	return fmt.Sprintf("%s:%d:%d:%d:%s", id, dir.Dev, dir.Ino, root.ino, s.Dir), nil
}

type SearchDocument struct {
	ID                                    source.ArticleID
	Seq, SnapshotID                       int64
	MD                                    Artifact
	Title, Author, Site, URL, PublishedAt string
}

type SearchRecord struct {
	SearchDocument
	Subscribed bool
	Origins    string
}

// SearchRecords materializes one catalog snapshot before any filesystem reads.
// A nil selection requests all articles, including those without a Markdown file.
func SearchRecords(ctx context.Context, q Queryer, ids []source.ArticleID, subscription int64) (map[source.ArticleID]SearchRecord, error) {
	query := `SELECT a.id,a.seq,coalesce(v.id,0),coalesce(m.id,0),coalesce(m.kind,''),coalesce(m.key,''),coalesce(m.size,0),coalesce(m.sha256,''),
 a.title,a.author,a.adapter,a.url,coalesce(a.published_at,''),`
	var args []any
	if ids == nil {
		query += `1,''`
	} else {
		query += `?=0 OR EXISTS(SELECT 1 FROM discoveries d JOIN discovery_origins o USING(discovery_id) WHERE d.article_id=a.id AND o.subscription_id=?),
 (SELECT coalesce(group_concat(name,', '),'') FROM (SELECT DISTINCT s.source_id,s.name FROM discoveries d JOIN discovery_origins o USING(discovery_id)
 JOIN subscriptions u USING(subscription_id) JOIN sources s USING(source_id) WHERE d.article_id=a.id ORDER BY s.name,s.source_id))`
		args = append(args, subscription, subscription)
	}
	query += ` FROM articles a LEFT JOIN snapshots v ON v.id=a.current_snapshot_id AND v.article_id=a.id LEFT JOIN artifacts m ON m.id=v.md_id AND m.article_id=a.id`
	if ids != nil {
		query += ` WHERE a.id IN (` + strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",") + `)`
		for _, id := range ids {
			args = append(args, id)
		}
	}
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer closeRows(rows)
	records := make(map[source.ArticleID]SearchRecord)
	for rows.Next() {
		var d SearchRecord
		if err = rows.Scan(&d.ID, &d.Seq, &d.SnapshotID, &d.MD.ID, &d.MD.Kind, &d.MD.Key, &d.MD.Size, &d.MD.SHA256, &d.Title, &d.Author, &d.Site, &d.URL, &d.PublishedAt, &d.Subscribed, &d.Origins); err != nil {
			return nil, err
		}
		d.MD.ArticleID = d.ID
		records[d.ID] = d
	}
	return records, rows.Err()
}

func SearchSubscriptions(ctx context.Context, q Queryer) ([]LibrarySubscription, error) {
	rows, err := q.QueryContext(ctx, `SELECT subscription_id,name FROM subscriptions JOIN sources USING(source_id) ORDER BY name,subscription_id`)
	if err != nil {
		return nil, err
	}
	defer closeRows(rows)
	var all []LibrarySubscription
	for rows.Next() {
		var opt LibrarySubscription
		if err = rows.Scan(&opt.ID, &opt.Name); err != nil {
			return nil, err
		}
		all = append(all, opt)
	}
	return all, rows.Err()
}
