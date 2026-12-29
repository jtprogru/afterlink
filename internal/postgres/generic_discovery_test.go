//go:build slice

package postgres

import (
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/jtprogru/afterlink/internal/article"
	"github.com/jtprogru/afterlink/internal/feeds"
	"github.com/jtprogru/afterlink/internal/httpclient"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
	"github.com/jtprogru/afterlink/internal/worker"
)

func (s *deletionSlice) testGenericPublication() {
	t, ctx := s.T, s.ctx
	t.Helper()
	const raw = "https://notes.example/posts/storage"
	a, err := source.Resolve(raw)
	s.must(err)
	const rss = `<rss version="2.0"><channel><item><link>` + raw + `#backup</link></item></channel></rss>`
	const atom = `<feed xmlns="http://www.w3.org/2005/Atom"><entry><link href="https://NOTES.example/posts/storage"/></entry></feed>`
	const end = "Проверяем завершение архива"
	const image = "https://cdn.example/diagram.gif"
	const gif = "GIF89a\x01\x00\x01\x00\x80\x00\x00\x00\x00\x00\xff\xff\xff,\x00\x00\x00\x00\x01\x00\x01\x00\x00\x02\x02D\x01\x00;"
	html := `<link rel="canonical" href="/posts/storage"><article><h1>Копии</h1><div itemprop="articleBody"><img src="` + image + `"><pre><code>check --offline</code></pre>` +
		strings.Repeat(`<p>`+strings.Repeat("Полный текст публикации. ", 6)+`</p>`, 2) + `<p>` + end + `</p></div></article>`
	var want, mime, body string
	var requests int
	c := &httpclient.Client{Now: s.clock, Policy: httpclient.DefaultPolicy(), Transport: sliceTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != want || s.sliceConn().PgConn().TxStatus() != 'I' {
			t.Fatal("лишний GET или запрос в транзакции", r.URL)
		}
		requests++
		resp := &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {mime}}, Body: io.NopCloser(strings.NewReader(body))}
		if want == raw {
			s.now += 7000
			want, mime, body = image, "image/gif", gif
		}
		return resp, nil
	})}
	var feed int64
	for _, f := range []struct{ link, mime, body string }{{"https://publisher.example/rss", "application/rss+xml", rss}, {"https://aggregator.example/atom", "application/atom+xml", atom}} {
		want, mime, body = f.link, f.mime, f.body
		feed, _, err = s.CreateFeed(ctx, "", want, 5, &s.now)
		s.must(err)
		_, err = feeds.PollOne(ctx, s.Library, c, feed, 0)
		s.must(err)
	}
	page, err := s.Inbox(ctx, store.InboxFilter{SubscriptionID: directSubscriptionID(s.T, s.Library, feed), State: "new", Sort: "seen", Page: 1})
	s.must(err)
	if len(page.Items) != 1 || len(page.Items[0].Feeds) != 2 || !page.Items[0].Supported || page.Items[0].ArticleID != "" {
		t.Fatal("ожидалась одна находка из двух лент", page.Items)
	}
	s.must(s.DecideDiscovery(ctx, page.Items[0].ID, "new", "save", s.now))
	added, err := s.AddArticles(ctx, []source.Address{a}, s.now)
	s.must(err)
	if added[0].Inserted || requests != 2 {
		t.Fatal("повторное добавление или преждевременная загрузка")
	}
	id := a.ArticleID()
	s.check(`SELECT NOT EXISTS(SELECT FROM jobs WHERE article_id=$1)`, id)
	want, mime, body = raw, "text/html", html
	job, err := s.StartDownload(ctx, id, 0)
	s.must(err)
	v, err := worker.Download(ctx, s.Library, job, c)
	s.must(err)
	data, err := s.ReadSnapshot(ctx, id, v, "html")
	s.must(err)
	doc, err := source.Extract(ctx, a, data)
	s.must(err)
	picture, kind, err := s.ReadImage(ctx, id, v, article.ImageHash(image))
	s.must(err)
	if kind != "image/gif" || string(picture) != gif {
		t.Fatal("иллюстрация снимка не совпала")
	}
	reader, err := article.Reader(doc.Body, map[string]string{image: "/assets/diagram.gif"})
	s.must(err)
	md, err := s.ReadSnapshot(ctx, id, v, "md")
	s.must(err)
	if requests != 4 || string(data) != html || !strings.Contains(string(reader), end) || !strings.Contains(string(md), end) ||
		!strings.Contains(string(reader), `src="/assets/diagram.gif"`) || !strings.Contains(string(md), "```\ncheck --offline\n```") {
		t.Fatal("лишние запросы или потеря конца статьи")
	}
	_, err = s.UpdateIndex(ctx)
	s.must(err)
	results, err := s.Find(ctx, url.Values{"site": {a.Adapter}, "q": {`"` + end + `"`}})
	s.must(err)
	if len(results.Hits) != 1 || results.Hits[0].ID != id || results.Hits[0].SnapshotID != v {
		t.Fatal("не найден последний абзац", results.Hits)
	}
}

const seedLegacyDiscovery = `WITH seen AS (INSERT INTO public.feed_seen VALUES ($1,$2,10,20)),
	keys AS (INSERT INTO public.feed_keys VALUES ($1,$3,$2)),
	history AS (INSERT INTO public.subscription_seen
		SELECT subscription_id,feed_id,$2 FROM public.direct_feeds WHERE feed_id=$1 RETURNING subscription_id,feed_id),
	d AS (INSERT INTO public.discoveries(identity,identity_digest,url,first_seen_at,last_seen_at,title,decision,reaction)
		VALUES ('url:'||$4,$2,$4,10,20,$5,'skipped','like') RETURNING discovery_id)
	INSERT INTO public.discovery_origins(discovery_id,subscription_id,feed_id,first_seen_at,last_seen_at)
	SELECT discovery_id,subscription_id,feed_id,10,20 FROM d CROSS JOIN history RETURNING discovery_id`

const seedLegacyOrigin = `WITH seen AS (INSERT INTO public.feed_seen(feed_id,identity_digest)
	SELECT $1,identity_digest FROM public.discoveries WHERE discovery_id=$2 RETURNING feed_id,identity_digest),
	history AS (INSERT INTO public.subscription_seen
		SELECT subscription_id,feed_id,identity_digest FROM seen JOIN public.direct_feeds USING(feed_id) RETURNING subscription_id,feed_id)
	INSERT INTO public.discovery_origins(discovery_id,subscription_id,feed_id,first_seen_at,last_seen_at)
	SELECT $2,subscription_id,feed_id,12,17 FROM history`

func testGenericHistory(t *testing.T, l *Library, now int64) {
	t.Helper()
	ctx := t.Context()
	s := &deletionSlice{t, ctx, l, feedWriter(t, ctx, l), now}
	s.testGenericPublication()
	first, second := s.active("generic-first"), s.active("generic-second")
	candidate := func(raw string) store.FeedCandidate {
		t.Helper()
		a, err := source.Resolve(raw)
		s.must(err)
		identity := store.ArticleIdentity(a)
		digest := feeds.Digest(identity)
		return store.FeedCandidate{Address: a, Identity: identity, Digest: digest, Key: "link:" + digest, URL: raw}
	}
	old := func(item store.FeedCandidate) string { return feeds.Digest("url:" + item.URL) }
	seed := func(item store.FeedCandidate) int64 {
		t.Helper()
		var id int64
		s.must(l.conn.QueryRow(ctx, seedLegacyDiscovery, first, old(item), feeds.Digest("link:"+old(item)), item.URL, "Заголовок").Scan(&id))
		return id
	}
	post := candidate("https://notes.example/" + strings.Repeat("q", 4000))
	slash := candidate(post.URL + "/")
	id, neighbor := seed(post), seed(slash)
	s.exec(seedLegacyOrigin, second, id)
	page, err := l.Inbox(ctx, store.InboxFilter{SubscriptionID: directSubscriptionID(t, l, second), State: "skipped", Sort: "seen", Page: 1})
	if err != nil || len(page.Items) != 1 || page.Items[0].ID != id || !page.Items[0].Supported || len(page.Items[0].Feeds) != 2 {
		t.Fatal("старая находка до записи", err)
	}
	s.check(`SELECT identity_digest=$2 AND article_id IS NULL FROM discoveries WHERE discovery_id=$1`, id, old(post))
	s.must(l.DecideDiscovery(ctx, id, "skipped", "save", now))
	s.check(`SELECT count(*)=2 AND bool_and(identity_digest=$1) FROM feed_seen WHERE identity_digest IN ($1,$2)`, post.Digest, old(post))
	s.check(`SELECT item_key_digest=$2 FROM feed_keys WHERE identity_digest=$1`, post.Digest, feeds.Digest(post.Key))
	s.check(`SELECT identity_digest=$2 AND article_id IS NULL FROM discoveries WHERE discovery_id=$1`, neighbor, old(slash))
	added, err := l.AddArticles(ctx, []source.Address{post.Address, slash.Address}, now)
	if err != nil || added[0].Inserted || !added[1].Inserted {
		t.Fatal("ручное добавление", added, err)
	}
	s.check(`SELECT identity_digest=$2 AND article_id=$3 AND decision='skipped' AND reaction='like' FROM discoveries WHERE discovery_id=$1`, neighbor, slash.Digest, slash.Address.ArticleID())

	baseline := candidate("https://notes.example/baseline?x=1&x=2")
	baseline.Key = "guid:unchanged"
	s.exec(`WITH seen AS (INSERT INTO feed_seen VALUES ($1,$2,3,7) RETURNING feed_id,identity_digest)
		INSERT INTO subscription_seen SELECT subscription_id,feed_id,identity_digest FROM seen JOIN public.direct_feeds USING(feed_id)`, first, old(baseline))
	s.exec(`INSERT INTO feed_keys VALUES ($1,$2,$3)`, first, feeds.Digest(baseline.Key), old(baseline))
	poll := candidate("https://notes.example/poll")
	pollID := seed(poll)
	manual := candidate("https://notes.example/manual")
	_, err = l.AddArticles(ctx, []source.Address{manual.Address}, now)
	s.must(err)
	issue := store.FeedIssue{Format: "RSS", Read: 4, Candidates: []store.FeedCandidate{post, baseline, poll, manual}}
	accept := func() error {
		_, _, err := l.AcceptFeed(ctx, s.claim(first), s.clock, issue)
		return err
	}
	s.must(accept())
	s.check(`SELECT NOT EXISTS(SELECT FROM discoveries WHERE identity_digest=$1) AND first_seen_at=3 FROM feed_seen JOIN feed_keys USING(feed_id,identity_digest) WHERE identity_digest=$1 AND item_key_digest=$2`, baseline.Digest, feeds.Digest(baseline.Key))
	s.check(`SELECT article_id=$2 FROM discoveries WHERE identity_digest=$1`, manual.Digest, manual.Address.ArticleID())
	s.check(`SELECT identity_digest=$2 AND decision='skipped' AND reaction='like' AND article_id IS NULL FROM discoveries WHERE discovery_id=$1`, pollID, poll.Digest)
	slices.Reverse(issue.Candidates)
	issue.ImportCurrent = true
	s.must(accept())
	s.check(`SELECT count(*)=1 AND bool_and(article_id IS NULL) FROM discoveries WHERE identity_digest=$1`, baseline.Digest)
	s.check(`SELECT first_seen_at=12 AND last_seen_at=17 FROM discovery_origins WHERE discovery_id=$1 AND feed_id=$2`, id, second)
	s.check(`SELECT count(*)=2 FROM discovery_origins WHERE discovery_id=$1`, id)
	s.check(`SELECT d.identity=$2 AND d.article_id=$3 AND d.decision='saved' AND d.reaction='like' AND d.first_seen_at=10
		AND a.origin='inbox' AND a.initial_metadata->>'Title'='Заголовок' AND NOT EXISTS(SELECT FROM jobs WHERE article_id=a.id)
		FROM discoveries d JOIN articles a ON a.id=d.article_id WHERE d.discovery_id=$1`, id, post.Identity, post.Address.ArticleID())
	duringAddition(t, ctx, l, s.second, poll.Address, false, func() error {
		return s.second.DecideDiscovery(ctx, pollID, "skipped", "save", s.now)
	})
	s.check(`SELECT article_id=$2 AND decision='skipped' FROM discoveries WHERE discovery_id=$1`, pollID, poll.Address.ArticleID())

	// Совпадения отпечатков недостаточно, даже когда Resolve вернёт прежний адрес.
	s.exec(`UPDATE discoveries SET url=url||'#changed' WHERE discovery_id=$1`, id)
	if err := accept(); !errors.Is(err, store.ErrConflict) {
		t.Fatal("выпуск принят при подмене URL", err)
	}
	if err := l.DecideDiscovery(ctx, id, "skipped", "save", now); !errors.Is(err, store.ErrConflict) {
		t.Fatal("сохранение подменённого адреса", err)
	}
	other := candidate("https://notes.example/other")
	otherID := seed(other)
	if _, err := l.AddArticles(ctx, []source.Address{other.Address, post.Address}, now); !errors.Is(err, store.ErrConflict) {
		t.Fatal("принята подмена в пакете", err)
	}
	s.check(`SELECT identity_digest=$2 AND article_id IS NULL FROM discoveries WHERE discovery_id=$1`, otherID, old(other))
	oldLink, newLink := feeds.Digest("link:"+old(other)), feeds.Digest(other.Key)
	for _, tc := range []struct {
		feed int64
		key  string
	}{{first, newLink}, {second, oldLink}, {second, newLink}} {
		s.exec(`INSERT INTO feed_keys VALUES ($1,$2,$3)`, tc.feed, tc.key, post.Digest)
		if _, err := l.AddArticles(ctx, []source.Address{other.Address}, now); !errors.Is(err, store.ErrConflict) {
			t.Fatal("не замечен чужой ключ без GUID", tc, err)
		}
		s.check(`SELECT identity_digest=$2 AND article_id IS NULL FROM discoveries WHERE discovery_id=$1`, otherID, old(other))
		s.check(`SELECT item_key_digest=$2 FROM feed_keys WHERE identity_digest=$1`, old(other), oldLink)
		s.check(`SELECT identity_digest=$3 FROM feed_keys WHERE feed_id=$1 AND item_key_digest=$2`, tc.feed, tc.key, post.Digest)
		s.exec(`DELETE FROM feed_keys WHERE feed_id=$1 AND item_key_digest=$2`, tc.feed, tc.key)
	}
	s.exec(`UPDATE discoveries SET url=$2 WHERE discovery_id=$1`, otherID, slash.URL)
	if _, err := l.AddArticles(ctx, []source.Address{other.Address}, now); !errors.Is(err, store.ErrConflict) {
		t.Fatal("принята подмена старого URL", err)
	}
	s.exec(`UPDATE discoveries SET url=$2 WHERE discovery_id=$1`, otherID, other.URL)
	s.exec(`INSERT INTO discoveries(identity,identity_digest,url,first_seen_at,last_seen_at) VALUES ($1,$2,$3,30,30)`, other.Identity, other.Digest, other.URL)
	if err := l.DecideDiscovery(ctx, otherID, "skipped", "save", now); !errors.Is(err, store.ErrConflict) {
		t.Fatal("слиты две находки", err)
	}
	s.check(`SELECT count(*)=2 AND bool_and(article_id IS NULL) FROM discoveries WHERE url=$1`, other.URL)
}
