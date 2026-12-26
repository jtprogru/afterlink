package migrate

import (
	"reflect"
	"strings"
	"testing"

	"github.com/jtprogru/afterlink/internal/feeds"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

func oldFeeds(t *testing.T) *store.Store {
	t.Helper()
	ctx := t.Context()
	s, err := store.Open(ctx, sourceDir(t), false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	addr, err := source.Resolve("https://habr.com/ru/articles/42/")
	if err != nil {
		t.Fatal(err)
	}
	id, _, err := s.AddArticle(ctx, addr, 1)
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.Writer.ExecContext(ctx, `INSERT INTO sources(source_id,name,home_url) VALUES(1,'Наука','https://habr.com/'),(2,'Новости','https://habr.com/'),(3,'Без ленты','https://other.example/');
		INSERT INTO source_scopes VALUES(1,'habr.com','/ru/'),(2,'habr.com','/'),(3,'other.example','/');
		INSERT INTO feeds(feed_id,url,interval_minutes,format,revision,lease_token,lease_until) VALUES
			(7,'https://delivery.example/list?token=private-value',15,'RSS',8,'private-lease',100),
			(9,'https://delivery.example/old-private-id',30,NULL,2,NULL,NULL);
		INSERT INTO subscriptions VALUES(1,1,7,'active',1,2),(2,2,7,'paused',2,3),(3,2,9,'retired',1,2);
		INSERT INTO subscription_seen VALUES(1,?1),(2,?1),(3,?1);
		INSERT INTO feed_keys VALUES(7,'guid:42',?1),(7,'id:42',?1),(9,'link:'||?1,?1);
		INSERT INTO discoveries(discovery_id,identity,url,first_seen_at,last_seen_at,decision,article_id)
			VALUES(12,'article:habr.com:42','https://habr.com/ru/companies/acme/articles/42/?from=feed',10,40,'skipped',?2);
		INSERT INTO discovery_origins VALUES(12,1,7,'guid:42',10,20),(12,2,7,'id:42',11,40)`, feeds.Digest(store.ArticleIdentity(addr)), id)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestReadFeeds(t *testing.T) {
	s := oldFeeds(t)
	p, err := readFeeds(t.Context(), s.DB)
	if err != nil {
		t.Fatal(err)
	}
	if p.count != 2 || p.merged != 1 || p.conflicts != 1 || p.discoveries != 1 || p.origins != 1 {
		t.Fatal("неверная сводка переноса")
	}
	const raw = "https://delivery.example/list?token=private-value"
	if !reflect.DeepEqual(p.feeds[0][:6], []any{int64(7), "", "delivery.example", feeds.Digest(raw), raw, "paused"}) ||
		!reflect.DeepEqual(p.feeds[1][:6], []any{int64(9), "Новости", "delivery.example", feeds.Digest("https://delivery.example/old-private-id"), nil, "retired"}) {
		t.Fatal("подписки перенесены неверно")
	}
	if !reflect.DeepEqual(p.feeds[0][20:], []any{(*int64)(nil), (*int64)(nil)}) {
		t.Fatal("разные начальные границы перенесены как общая")
	}
	digest := feeds.Digest("article:habr.com:42")
	if !reflect.DeepEqual(p.seen, [][]any{{int64(7), digest}, {int64(9), digest}}) || !reflect.DeepEqual(p.keys, [][]any{
		{int64(7), feeds.Digest("guid:42"), digest}, {int64(7), feeds.Digest("id:42"), digest}, {int64(9), feeds.Digest("link:" + digest), digest},
	}) {
		t.Fatal("потеря или повторное хеширование ключей")
	}
	if !reflect.DeepEqual(p.links, [][]any{{int64(12), int64(7), int64(10), int64(40)}}) {
		t.Fatal("не свернуты даты либо добавлена связь начальной границы")
	}
}

func TestFeedUnsupported(t *testing.T) {
	s := oldFeeds(t)
	const raw = "https://other.example/part?from=feed&from=site"
	const identity = "url:" + raw
	_, err := s.Writer.ExecContext(t.Context(), `INSERT INTO subscription_seen VALUES(3,?1);
		INSERT INTO feed_keys VALUES(9,'id:other',?1);
		INSERT INTO discoveries(discovery_id,identity,url,first_seen_at,last_seen_at) VALUES(14,?2,?3,10,20);
		INSERT INTO discovery_origins VALUES(14,3,9,'id:other',10,20)`, feeds.Digest(identity), identity, raw)
	if err != nil {
		t.Fatal(err)
	}
	p, err := readFeeds(t.Context(), s.DB)
	if err != nil || p.discoveries != 2 || p.origins != 2 || !reflect.DeepEqual(p.finds[1][:4], []any{int64(14), identity, feeds.Digest(identity), raw}) {
		t.Fatal("потеряна находка без адаптера", err)
	}
}

func TestReadLegacyDiscovery(t *testing.T) {
	for _, raw := range []string{
		"https://www.toptal.com/developers/android/example-post/?from=rss",
		"https://stackabuse.com/example-post",
		"https://www.atlassian.com/blog/bitbucket/example-post/?utm_source=rss",
		"https://www.reddit.com/r/Example/comments/1abcdef/example_post/",
	} {
		t.Run(raw, func(t *testing.T) { testReadLegacyDiscovery(t, raw) })
	}
}

func testReadLegacyDiscovery(t *testing.T, raw string) {
	s := oldFeeds(t)
	ctx := t.Context()
	identity := "url:" + raw
	digest := feeds.Digest(identity)
	_, err := s.Writer.ExecContext(ctx, `INSERT INTO subscription_seen VALUES(3,?1);
		INSERT INTO feed_keys VALUES(9,'link:'||?1,?1);
		INSERT INTO discoveries(discovery_id,identity,url,first_seen_at,last_seen_at) VALUES(14,?2,?3,10,20);
		INSERT INTO discovery_origins VALUES(14,3,9,'link:'||?1,10,20)`, digest, identity, raw)
	if err != nil {
		t.Fatal(err)
	}
	p, err := readFeeds(ctx, s.DB)
	if err != nil || p.discoveries != 2 || !reflect.DeepEqual(p.finds[1][:4], []any{int64(14), identity, digest, raw}) {
		t.Fatal("потеряна находка до появления адаптера", err)
	}
	if _, err := s.Writer.ExecContext(ctx, `UPDATE discoveries SET url=url||'2' WHERE discovery_id=14`); err != nil {
		t.Fatal(err)
	}
	if _, err := readFeeds(ctx, s.DB); err == nil {
		t.Fatal("принят чужой ключ url:")
	}
	a, err := source.Resolve(raw)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Writer.ExecContext(ctx, `INSERT INTO articles(id,adapter,external_key,url,seq,origin,created_at,updated_at) VALUES(?1,?2,?3,?4,2,'manual',21,21);
		UPDATE discoveries SET url=?5,article_id=?1 WHERE discovery_id=14`, a.ArticleID(), a.Adapter, a.ExternalKey, a.URL, raw); err != nil {
		t.Fatal(err)
	}
	if _, err := readFeeds(ctx, s.DB); err == nil {
		t.Fatal("принят прежний ключ у сохранённой находки")
	}
	if _, err := s.Writer.ExecContext(ctx, `UPDATE discoveries SET article_id=NULL WHERE discovery_id=14`); err != nil {
		t.Fatal(err)
	}
	if err := s.DecideDiscovery(ctx, 14, "new", "save", 30); err != nil {
		t.Fatal(err)
	}
	if _, err := readFeeds(ctx, s.DB); err != nil {
		t.Fatal("не перенесены обновлённые ключи", err)
	}
}

func TestFeedConflicts(t *testing.T) {
	for name, stmt := range map[string]string{
		"missing scope":           `DELETE FROM source_scopes WHERE source_id=1`,
		"missing subscriptions":   `INSERT INTO feeds(feed_id,url) VALUES(10,'https://delivery.example/private-id')`,
		"unsafe feed":             `UPDATE feeds SET url='https://localhost/private-id' WHERE feed_id=9`,
		"untyped key":             `INSERT INTO feed_keys SELECT feed_id,'private-id',identity_digest FROM feed_keys WHERE item_key='guid:42'`,
		"wrong link key":          `UPDATE feed_keys SET item_key='link:private-id' WHERE feed_id=9`,
		"wrong key identity":      `INSERT INTO subscription_seen SELECT 1,lower(hex(zeroblob(32))); UPDATE feed_keys SET identity_digest=lower(hex(zeroblob(32))) WHERE item_key='guid:42'`,
		"missing observation":     `DELETE FROM subscription_seen WHERE subscription_id=2`,
		"orphan observation":      `INSERT INTO subscription_seen VALUES(1,'private-id')`,
		"no article":              `UPDATE discoveries SET article_id=NULL`,
		"wrong article":           `UPDATE discoveries SET url='https://habr.com/ru/articles/43/'`,
		"unsafe link":             `UPDATE discoveries SET url='https://habr.com/ru/articles/42/?token=private-id'`,
		"reflected token":         `UPDATE discoveries SET title='private-%76alue'`,
		"postgres NUL":            `UPDATE discoveries SET title='invalid'||char(0)`,
		"reflected token in link": `UPDATE discoveries SET url='https://habr.com/ru/articles/42/?from=private-%76alue'`,
		"backwards origin":        `UPDATE discovery_origins SET last_seen_at=1 WHERE subscription_id=2`,
		"validator":               `UPDATE feeds SET etag='private-value' WHERE feed_id=7`,
		"unknown origin":          `DELETE FROM discovery_origins`,
	} {
		t.Run(name, func(t *testing.T) {
			s := oldFeeds(t)
			if _, err := s.Writer.ExecContext(t.Context(), stmt); err != nil {
				t.Fatal(err)
			}
			p, err := readFeeds(t.Context(), s.DB)
			if err == nil || p.count != 0 || strings.Contains(err.Error(), "private-") || strings.Contains(err.Error(), "https:") {
				t.Fatal("конфликт пропущен или раскрыты данные")
			}
		})
	}
}
