package store

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jtprogru/afterlink/internal/source"
)

func TestLegacyDiscovery(t *testing.T) {
	for _, tc := range []struct{ host, oldPath, path, key string }{
		{"www.toptal.com", "developers/android/example-post/?from=rss", "developers/android/example-post", "developers/android/example-post"},
		{"stackabuse.com", "example-post", "example-post/", "example-post"},
		{"www.atlassian.com", "blog/bitbucket/example-post/?utm_source=rss", "blog/bitbucket/example-post", "blog/bitbucket/example-post"},
		{"www.reddit.com", "r/Example/comments/1abcdef/example_post/", "r/Example/comments/1abcdef/renamed_post/", "1abcdef"},
	} {
		t.Run(tc.host, func(t *testing.T) {
			base := "https://" + tc.host + "/"
			testLegacyDiscovery(t, base+tc.oldPath, base+tc.path, "article:"+tc.host+":"+tc.key)
		})
	}
	const raw = "https://habr.com/ru/articles/42/"
	if (Discovery{URL: raw}).SupportsIdentity("url:" + raw) {
		t.Fatal("принят прежний ключ у давнего адаптера")
	}
}

func testLegacyDiscovery(t *testing.T, raw, current, identity string) {
	addr, err := source.Resolve(current)
	rootOK(t, err)
	previous, err := source.Resolve(raw)
	rootOK(t, err)
	old := fmt.Sprintf("%x", sha256.Sum256([]byte("url:"+raw)))
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(identity)))
	for _, action := range []string{"inbox", "manual", "observe", "baseline", "conflict", "two-urls"} {
		t.Run(action, func(t *testing.T) {
			ctx := t.Context()
			s, _ := jobStore(t)
			_, err := s.Writer.ExecContext(ctx, `INSERT INTO sources(name,home_url) VALUES('Блог','https://feed.example/');
				INSERT INTO feeds(url) VALUES('https://feed.example/rss'),('https://feed.example/atom');
				INSERT INTO subscriptions VALUES(1,1,1,'active',1,2),(2,1,2,'active',1,2);
				INSERT INTO subscription_seen VALUES(1,?1),(2,?1);
				INSERT INTO feed_keys VALUES(1,'guid:post',?1),(2,'link:'||?1,?1)`, old)
			rootOK(t, err)
			if action != "baseline" {
				_, err = s.Writer.ExecContext(ctx, `INSERT INTO discoveries(discovery_id,identity,url,title,decision,first_seen_at,last_seen_at)
					VALUES(7,'url:'||?1,?1,'Пример','skipped',3,4);
					INSERT INTO discovery_origins VALUES(7,1,1,'guid:post',3,4),(7,2,2,'link:'||?2,4,4)`, raw, old)
				rootOK(t, err)
			}
			switch action {
			case "inbox":
				page, err := s.Inbox(ctx, InboxFilter{State: "skipped", Sort: "seen", Page: 1})
				rootOK(t, err)
				if len(page.Items) != 1 || !page.Items[0].Supported {
					t.Error("нельзя сохранить прежнюю находку")
				}
				rootOK(t, s.DecideDiscovery(ctx, 7, "skipped", "save", 5))
				jobAssert(t, s, `SELECT decision='saved' AND a.title='Пример' AND a.origin='inbox' FROM discoveries d JOIN articles a ON d.article_id=a.id WHERE a.id=?`, addr.ArticleID())
			case "manual":
				_, _, err = s.AddArticle(ctx, addr, 5)
				rootOK(t, err)
				jobAssert(t, s, `SELECT article_id IS ? AND decision='skipped' FROM discoveries`, addr.ArticleID())
			case "observe", "baseline":
				item := FeedCandidate{Address: addr, URL: addr.URL, Key: "guid:post", Identity: identity, Digest: digest, Matches: []FeedScope{{ID: 1}}}
				items := []FeedCandidate{item}
				if action == "baseline" {
					// Вариант без слеша узнаём даже без старой ссылки в выпуске.
					if raw+"/" != addr.URL {
						// Псевдоним со старой границы приходит после того же GUID.
						item.URL, item.Address = raw, previous
						items = append(items, item)
					}
				} else {
					_, err = s.Writer.ExecContext(ctx, `INSERT INTO subscription_seen VALUES(2,?1);
						INSERT INTO feed_keys VALUES(2,'link:'||?1,?1)`, digest)
					rootOK(t, err)
				}
				_, err = s.Writer.ExecContext(ctx, `UPDATE feeds SET lease_token='test',lease_until=10 WHERE feed_id=1`)
				rootOK(t, err)
				lease := FeedLease{ID: 1, Token: "test", Revision: 1, Interval: 300000}
				_, _, err = s.AcceptFeed(ctx, lease, func() time.Time { return time.UnixMilli(5) }, FeedIssue{Format: "RSS", Candidates: items})
				rootOK(t, err)
				if action == "baseline" {
					jobAssert(t, s, `SELECT count(*)=0 FROM discoveries`)
				} else {
					jobAssert(t, s, `SELECT decision='skipped' AND last_seen_at=5 AND article_id IS NULL FROM discoveries`)
				}
			case "conflict", "two-urls":
				other := identity
				if action == "two-urls" {
					other = "url:" + addr.URL
				}
				_, err = s.Writer.ExecContext(ctx, `INSERT INTO discoveries(identity,url,first_seen_at,last_seen_at) VALUES(?,?,5,5)`, other, addr.URL)
				rootOK(t, err)
				if _, _, err = s.AddArticle(ctx, addr, 6); !errors.Is(err, ErrConflict) {
					t.Fatalf("коллизия находок: %v", err)
				}
				jobAssert(t, s, `SELECT NOT EXISTS(SELECT 1 FROM articles WHERE id=?) AND (SELECT count(*) FROM feed_keys WHERE identity_digest=?)=2`, addr.ArticleID(), old)
				return
			}
			jobAssert(t, s, `SELECT count(*)=2 AND min(identity_digest=?1) AND max(item_key='link:'||?1) FROM feed_keys`, digest)
			jobAssert(t, s, `SELECT count(*)=2 AND min(identity_digest=?) FROM subscription_seen`, digest)
			jobAssert(t, s, `SELECT count(*)=0 FROM jobs`)
			if action != "baseline" {
				jobAssert(t, s, `SELECT count(*)=1 AND discovery_id=7 AND first_seen_at=3 AND identity=? AND url=? FROM discoveries`, identity, raw)
				jobAssert(t, s, `SELECT count(*)=2 FROM discovery_origins WHERE discovery_id=7`)
			}
		})
	}
}
