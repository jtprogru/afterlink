package store

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jtprogru/afterlink/internal/source"
)

func TestGenericLegacyDiscovery(t *testing.T) {
	const raw = "https://notes.example/posts/Storage?utm_source=rss"
	identity := fmt.Sprintf("article:notes.example:url-v1:%x", sha256.Sum256([]byte(raw)))
	testLegacyDiscovery(t, raw, raw, identity)
}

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

func TestAcceptFeedRollbackSummary(t *testing.T) {
	s, _ := jobStore(t)
	ctx := t.Context()
	_, err := s.Writer.ExecContext(ctx, `INSERT INTO feeds(url,lease_token,lease_until) VALUES('https://feed.example/rss','test',10);
		CREATE TRIGGER reject_summary BEFORE UPDATE OF summary ON feeds BEGIN SELECT raise(abort,'stop'); END`)
	rootOK(t, err)
	lease := FeedLease{ID: 1, Token: "test", Revision: 1, Interval: 300000}
	summary, next, err := s.AcceptFeed(ctx, lease, jobNow(5), FeedIssue{Format: "RSS", Read: 1, Outside: 1})
	if err == nil || summary != (FeedSummary{}) || next != 0 {
		t.Fatal("после отката не должно быть счётчиков и срока")
	}
}

func acceptTestFeed(t *testing.T, s *Store, items ...FeedCandidate) error {
	t.Helper()
	ctx := t.Context()
	_, err := s.Writer.ExecContext(ctx, `UPDATE feeds SET lease_token='test',lease_until=10 WHERE feed_id=1`)
	rootOK(t, err)
	lease := FeedLease{ID: 1, Token: "test", Revision: 1, Interval: 300000}
	_, _, err = s.AcceptFeed(ctx, lease, jobNow(5), FeedIssue{Format: "RSS", Candidates: items})
	return err
}

func testLegacyDiscovery(t *testing.T, raw, current, identity string) {
	addr, err := source.Resolve(current)
	rootOK(t, err)
	previous, err := source.Resolve(raw)
	rootOK(t, err)
	old := fmt.Sprintf("%x", sha256.Sum256([]byte("url:"+raw)))
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(identity)))
	actions := []string{"inbox", "manual", "observe", "baseline", "conflict"}
	if raw != addr.URL {
		actions = append(actions, "two-urls")
	} else {
		actions = append(actions, "link-conflict", "race")
	}
	for _, action := range actions {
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
			item := FeedCandidate{Address: addr, URL: addr.URL, Key: "guid:post", Identity: identity, Digest: digest, Matches: []FeedScope{{ID: 1}}}
			switch action {
			case "inbox":
				page, err := s.Inbox(ctx, InboxFilter{State: "skipped", Sort: "seen", Page: 1})
				rootOK(t, err)
				if len(page.Items) != 1 || !page.Items[0].Supported {
					t.Error("нельзя сохранить прежнюю находку")
				}
				jobAssert(t, s, `SELECT identity=? AND article_id IS NULL AND decision='skipped' FROM discoveries WHERE discovery_id=7`, "url:"+raw)
				rootOK(t, s.DecideDiscovery(ctx, 7, "skipped", "save", 5))
				rootOK(t, acceptTestFeed(t, s, item))
				jobAssert(t, s, `SELECT first_seen_at=4 AND last_seen_at=4 AND item_key='link:'||? FROM discovery_origins WHERE subscription_id=2`, digest)
				jobAssert(t, s, `SELECT decision='saved' AND a.title='Пример' AND a.origin='inbox' FROM discoveries d JOIN articles a ON d.article_id=a.id WHERE a.id=?`, addr.ArticleID())
			case "manual":
				_, _, err = s.AddArticle(ctx, addr, 5)
				rootOK(t, err)
				rootOK(t, acceptTestFeed(t, s, item))
				jobAssert(t, s, `SELECT article_id IS ? AND decision='skipped' AND a.origin='manual' AND a.title='' FROM discoveries d JOIN articles a ON a.id=d.article_id`, addr.ArticleID())
			case "observe", "baseline":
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
				rootOK(t, acceptTestFeed(t, s, items...))
				jobAssert(t, s, `SELECT count(*)=0 FROM articles WHERE id=?`, addr.ArticleID())
				if action == "baseline" {
					jobAssert(t, s, `SELECT count(*)=0 FROM discoveries`)
				} else {
					jobAssert(t, s, `SELECT decision='skipped' AND last_seen_at=5 AND article_id IS NULL FROM discoveries`)
				}
			case "race":
				other, err := Open(ctx, s.Dir, false)
				rootOK(t, err)
				t.Cleanup(func() { rootOK(t, other.Close()) })
				done := make(chan error, 1)
				go func() { done <- other.DecideDiscovery(ctx, 7, "skipped", "save", 5) }()
				_, _, err = s.AddArticle(ctx, addr, 5)
				rootOK(t, <-done)
				rootOK(t, err)
				jobAssert(t, s, `SELECT count(*)=1 FROM articles a JOIN discoveries d ON a.id=d.article_id WHERE a.id=? AND status='waiting'`, addr.ArticleID())
			case "link-conflict":
				_, err = s.Writer.ExecContext(ctx, `INSERT INTO feed_keys VALUES(2,'link:'||?,'other')`, digest)
				rootOK(t, err)
				if err := s.DecideDiscovery(ctx, 7, "skipped", "save", 5); !errors.Is(err, ErrConflict) {
					t.Fatalf("чужой ключ: %v", err)
				}
				jobAssert(t, s, `SELECT identity=? AND article_id IS NULL AND (SELECT count(*) FROM subscription_seen WHERE identity_digest=?)=2 FROM discoveries`, "url:"+raw, old)
				return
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

func TestGenericDiscoveryIdentity(t *testing.T) {
	const raw = "https://notes.example/posts/Storage"
	a, err := source.Resolve(raw)
	rootOK(t, err)
	legacy, identity := "url:"+raw, ArticleIdentity(a)
	if keys := LegacyKeys(a, raw); len(keys) != 1 || !keys[legacy] {
		t.Errorf("прежние ключи: %v", keys)
	}
	for _, suffix := range []string{"/", "?utm_source=rss", "#section"} {
		other := raw + suffix
		if LegacyDiscovery(a, "url:"+other, other) || LegacyDiscovery(a, legacy, other) || LegacyDiscovery(a, "url:"+other, raw) || len(LegacyKeys(a, other)) != 0 {
			t.Errorf("принят псевдоним %q", other)
		}
		if (Discovery{URL: other}).SupportsIdentity(identity) {
			t.Errorf("принята подмена адреса %q", other)
		}
	}
	d := Discovery{URL: raw, ArticleID: a.ArticleID()}
	if d.SupportsIdentity(legacy) || !d.SupportsIdentity(identity) || d.SupportsIdentity(identity+"1") {
		t.Error("неверная проверка ключа связанной находки")
	}
	d.ArticleID = "other"
	if d.SupportsIdentity(identity) {
		t.Error("принята чужая связь")
	}
}

func TestGenericDiscoveryExactURL(t *testing.T) {
	ctx := t.Context()
	s, _ := jobStore(t)
	raw := "https://notes.example/" + strings.Repeat("a", 3000)
	a, err := source.Resolve(raw)
	rootOK(t, err)
	_, err = s.Writer.ExecContext(ctx, `INSERT INTO sources(name,home_url) VALUES('Блог','https://feed.example/');
		INSERT INTO feeds(url) VALUES('https://feed.example/rss');
		INSERT INTO subscriptions VALUES(1,1,1,'active',1,2);
		INSERT INTO discoveries(identity,url,first_seen_at,last_seen_at) VALUES('url:'||?1,?1,1,1),('url:'||?2,?2,1,1)`, raw+"/", raw+"?utm_source=rss")
	rootOK(t, err)
	_, _, err = s.AddArticle(ctx, a, 3)
	rootOK(t, err)
	identity := ArticleIdentity(a)
	item := FeedCandidate{Address: a, URL: raw, Key: "guid:post", Identity: identity, Digest: identityDigest(identity), Matches: []FeedScope{{ID: 1}}}
	repeat := item
	repeat.Key = "guid:changed"
	rootOK(t, acceptTestFeed(t, s, item, repeat))
	rootOK(t, acceptTestFeed(t, s, repeat, item))
	jobAssert(t, s, `SELECT count(*)=2 FROM discoveries WHERE identity='url:'||url AND article_id IS NULL`)
	jobAssert(t, s, `SELECT count(*)=1 AND url=? AND article_id=? FROM discoveries JOIN discovery_origins USING(discovery_id)`, raw, a.ArticleID())
	jobAssert(t, s, `SELECT count(*)=2 AND min(identity_digest=?) FROM feed_keys`, item.Digest)
}

func TestGenericDiscoveryConflict(t *testing.T) {
	ctx := t.Context()
	a, err := source.Resolve("https://notes.example/posts/Storage")
	rootOK(t, err)
	identity := ArticleIdentity(a)
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(identity)))
	for _, tc := range []string{"legacy-url", "legacy-linked", "article-url", "article-baseline", "discovery-url", "discovery-linked", "foreign-owner", "candidate-key", "candidate-url", "candidate-link"} {
		t.Run(tc, func(t *testing.T) {
			s, other := jobStore(t)
			_, err := s.Writer.ExecContext(ctx, `INSERT INTO sources(name,home_url) VALUES('Блог','https://feed.example/');
				INSERT INTO feeds(url) VALUES('https://feed.example/rss');
				INSERT INTO subscriptions VALUES(1,1,1,'active',1,2)`)
			rootOK(t, err)
			item := FeedCandidate{Address: a, URL: a.URL, Key: "guid:post", Identity: identity, Digest: digest, Matches: []FeedScope{{ID: 1}}}
			switch tc {
			case "foreign-owner":
				_, _, err = s.AddArticle(ctx, a, 3)
				rootOK(t, err)
				_, err = s.Writer.ExecContext(ctx, `INSERT INTO discoveries(identity,url,article_id,first_seen_at,last_seen_at) VALUES('url:https://other.example/post','https://other.example/post',?,1,1)`, a.ArticleID())
				rootOK(t, err)
				if _, _, err := s.AddArticle(ctx, a, 4); !errors.Is(err, ErrConflict) {
					t.Errorf("ручное добавление: %v", err)
				}
			case "candidate-link":
				item.Key = "link:" + identityDigest("url:"+a.URL)
			case "candidate-key":
				item.Identity += "1"
				item.Digest = fmt.Sprintf("%x", sha256.Sum256([]byte(item.Identity)))
			case "candidate-url":
				item.URL += "#section"
			case "article-url", "article-baseline":
				item.Matches[0].Priming = tc == "article-baseline"
				_, err = s.Writer.ExecContext(ctx, `INSERT INTO articles(id,adapter,external_key,url,seq,origin,created_at,updated_at) VALUES(?,?,?,?,2,'manual',1,1)`, a.ArticleID(), a.Adapter, a.ExternalKey, a.URL+"/")
				rootOK(t, err)
			default:
				key, raw := identity, a.URL
				if tc == "legacy-url" || tc == "legacy-linked" {
					key = "url:" + raw
				}
				var link any
				if tc == "legacy-linked" || tc == "discovery-linked" {
					link = other
				} else {
					raw += "#section"
				}
				_, err = s.Writer.ExecContext(ctx, `INSERT INTO discoveries(identity,url,article_id,first_seen_at,last_seen_at) VALUES(?,?,?,1,1)`, key, raw, link)
				rootOK(t, err)
				if err := s.DecideDiscovery(ctx, 1, "new", "save", 4); !errors.Is(err, ErrConflict) {
					t.Errorf("сохранение: %v", err)
				}
				if _, _, err := s.AddArticle(ctx, a, 4); !errors.Is(err, ErrConflict) {
					t.Errorf("ручное добавление: %v", err)
				}
				jobAssert(t, s, `SELECT count(*)=0 FROM articles WHERE id=?`, a.ArticleID())
			}
			if err := acceptTestFeed(t, s, item); !errors.Is(err, ErrConflict) {
				t.Errorf("опрос: %v", err)
			}
			jobAssert(t, s, `SELECT NOT EXISTS(SELECT 1 FROM subscription_seen) AND NOT EXISTS(SELECT 1 FROM feed_keys)`)
		})
	}
}
