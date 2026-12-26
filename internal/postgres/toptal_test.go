//go:build slice

package postgres

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jtprogru/afterlink/internal/article"
	"github.com/jtprogru/afterlink/internal/feeds"
	"github.com/jtprogru/afterlink/internal/httpclient"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
	"github.com/jtprogru/afterlink/internal/worker"
)

func testToptalHistory(t *testing.T, l *Library, feed, now int64) {
	t.Helper()
	ctx := t.Context()
	const base = "https://www.toptal.com/developers/go/"
	var rss strings.Builder
	rss.WriteString(`<rss version="2.0"><channel>`)
	ids := map[string]int64{}
	posts := map[string]struct{ raw, current string }{
		"save":      {base + "save/?from=rss", base + "save"},
		"manual":    {base + "manual/?from=rss", base + "manual"},
		"skip":      {base + "skip/?from=rss", base + "skip"},
		"stack":     {"https://stackabuse.com/example-post", "https://stackabuse.com/example-post/"},
		"atlassian": {"https://www.atlassian.com/blog/bitbucket/example-post/?utm_source=rss", "https://www.atlassian.com/blog/bitbucket/example-post"},
		"reddit":    {"https://www.reddit.com/r/Example/comments/1abcdef/example_post/", "https://www.reddit.com/r/Example/comments/1abcdef/renamed_post/"},
	}
	for slug, post := range posts {
		raw := post.raw
		old := feeds.Digest("url:" + raw)
		var id int64
		err := l.conn.QueryRow(ctx, `WITH seen AS (INSERT INTO public.feed_seen VALUES($1,$2,10,20)),
			keys AS (INSERT INTO public.feed_keys VALUES($1,$3,$2)), d AS (
			INSERT INTO public.discoveries(identity,identity_digest,url,first_seen_at,last_seen_at,decision,reaction)
			VALUES('url:'||$4,$2,$4,10,20,'skipped','like') RETURNING discovery_id)
			INSERT INTO public.discovery_origins SELECT discovery_id,$1,10,20 FROM d RETURNING discovery_id`, feed, old, feeds.Digest("guid:"+slug), raw).Scan(&id)
		if err != nil {
			t.Fatal(err)
		}
		ids[slug] = id
		rss.WriteString(`<item><link>` + post.current + `</link><guid isPermaLink="false">` + slug + `</guid></item>`)
	}
	rss.WriteString(`</channel></rss>`)
	// При переносе из SQLite даты есть у происхождения, но не у самого наблюдения.
	other, _, err := l.AddFeed(ctx, "Перенесённая", "https://import.example/rss", 30)
	if err != nil {
		t.Fatal(err)
	}
	_, err = l.conn.Exec(ctx, `WITH seen AS (INSERT INTO public.feed_seen(feed_id,identity_digest)
		SELECT $1,identity_digest FROM public.discoveries WHERE discovery_id=$2)
		INSERT INTO public.discovery_origins VALUES($2,$1,12,17)`, other, ids["skip"])
	if err != nil {
		t.Fatal(err)
	}
	page, err := l.Inbox(ctx, store.InboxFilter{SubscriptionID: feed, State: "skipped", Sort: "seen", Page: 1})
	if err != nil || len(page.Items) != len(posts) {
		t.Fatal("потеряны прежние находки", err)
	}
	for _, item := range page.Items {
		if !item.Supported {
			t.Fatal("старую находку нельзя сохранить до опроса", item.URL)
		}
	}
	if err := l.DecideDiscovery(ctx, ids["save"], "skipped", "save", now); err != nil {
		t.Fatal(err)
	}
	manual, _ := source.Resolve(base + "manual")
	if _, err := l.AddArticles(ctx, []source.Address{manual}, now); err != nil {
		t.Fatal(err)
	}
	var ok bool
	err = l.conn.QueryRow(ctx, `SELECT count(*)=2 AND bool_and(NOT EXISTS(SELECT FROM public.jobs j WHERE j.article_id=d.article_id)) FROM public.discoveries d WHERE discovery_id IN ($1,$2) AND article_id IS NOT NULL`, ids["save"], ids["manual"]).Scan(&ok)
	if err != nil || !ok {
		t.Fatal("нет привязки до опроса или уже есть задание", err)
	}
	c := &httpclient.Client{Now: func() time.Time { return time.UnixMilli(now) }, Policy: httpclient.DefaultPolicy(), Transport: sliceTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != "https://www.toptal.com/developers/blog.rss" {
			t.Fatal("лишний GET")
		}
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/rss+xml"}}, Body: io.NopCloser(strings.NewReader(rss.String()))}, nil
	})}
	if _, err := feeds.PollOne(ctx, l, c, feed, 0); err != nil {
		t.Fatal("повтор с прежним GUID", err)
	}
	for slug, id := range ids {
		a, err := source.Resolve(posts[slug].current)
		if err != nil {
			t.Fatal(err)
		}
		decision := "skipped"
		if slug == "save" {
			decision = "saved"
		}
		err = l.conn.QueryRow(ctx, `SELECT d.identity=$2 AND reaction='like' AND decision=$3 AND (article_id IS NULL)=$4
			AND d.first_seen_at=10 AND o.first_seen_at=10 AND s.first_seen_at=10 AND s.last_seen_at=$5
			FROM public.discoveries d JOIN public.discovery_origins o USING(discovery_id) JOIN public.feed_seen s USING(feed_id,identity_digest)
			JOIN public.feed_keys k USING(feed_id,identity_digest) WHERE discovery_id=$1 AND item_key_digest=$6`, id, store.ArticleIdentity(a), decision, slug != "save" && slug != "manual", now, feeds.Digest("guid:"+slug)).Scan(&ok)
		if err != nil || !ok {
			t.Fatal("потеря истории", slug, err)
		}
	}
	err = l.conn.QueryRow(ctx, `SELECT first_seen_at=12 AND last_seen_at IS NOT DISTINCT FROM 17 FROM public.discovery_origins WHERE feed_id=$1 AND discovery_id=$2`, other, ids["skip"]).Scan(&ok)
	if err != nil || !ok {
		t.Fatal("потеряны даты другой ленты после переноса", err)
	}
	// Две находки с отдельными решениями не должны сливаться автоматически.
	raw := base + "skip/"
	if _, err := l.conn.Exec(ctx, `INSERT INTO public.discoveries(identity,identity_digest,url,first_seen_at,last_seen_at) VALUES('url:'||$1,$2,$1,30,30)`, raw, feeds.Digest("url:"+raw)); err != nil {
		t.Fatal(err)
	}
	a, _ := source.Resolve(raw)
	if _, err := l.AddArticles(ctx, []source.Address{a}, now); !errors.Is(err, store.ErrConflict) {
		t.Fatal("коллизия", err)
	}
	saved, _ := source.Resolve(base + "save")
	testToptalDownload(t, l, saved, now+60000)
}

func testToptalDownload(t *testing.T, l *Library, a source.Address, now int64) {
	t.Helper()
	ctx := t.Context()
	const image = "https://bs-uploads.toptal.io/diagram.png"
	page := `<link rel="canonical" href="` + a.URL + `"><meta property="og:type" content="article"><article id="reading-progress-start"><h1>Проверка</h1><section data-testid="post-content"><div data-testid="body"><div class="blog_post_body"><p>Архивирование</p><pre><code>val x = 1</code></pre><img src="` + image + `"><img src="https://other.invalid/b.png"></div></div></section></article>`
	png := string(chart(t, 255))
	c := &httpclient.Client{Now: func() time.Time { return time.UnixMilli(now) }, Policy: httpclient.DefaultPolicy(), Transport: sliceTransport(func(r *http.Request) (*http.Response, error) {
		if l.conn.PgConn().TxStatus() != 'I' {
			t.Fatal("GET внутри транзакции")
		}
		now += 60000
		mime, body := "text/html", page
		switch r.URL.String() {
		case a.URL:
		case image:
			mime, body = "image/png", png
		default:
			t.Fatal("посторонний GET")
		}
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {mime}}, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	id := a.ArticleID()
	job, err := l.StartDownload(ctx, id, 0)
	if err != nil {
		t.Fatal(err)
	}
	v, err := worker.Download(ctx, l, job, c)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := l.ReadSnapshot(ctx, id, v, "html")
	if err != nil || string(raw) != page {
		t.Fatal("HTML", err)
	}
	md, err := l.ReadSnapshot(ctx, id, v, "md")
	if err != nil || !strings.Contains(string(md), "val x = 1") {
		t.Fatal("Markdown", err)
	}
	if img, _, err := l.ReadImage(ctx, id, v, article.ImageHash(image)); err != nil || string(img) != png {
		t.Fatal("рисунок", err)
	}
	doc, err := source.Extract(ctx, a, raw)
	if err != nil {
		t.Fatal(err)
	}
	body, err := article.Reader(doc.Body, map[string]string{image: "/images/diagram.png"})
	if err != nil || !strings.Contains(string(body), "/images/diagram.png") || strings.Contains(string(body), "https:") {
		t.Fatal("локальное чтение", err)
	}
	if _, err := l.UpdateIndex(ctx); err != nil {
		t.Fatal(err)
	}
	if hit, ok, err := l.FindFirst(ctx, "архивирование"); err != nil || !ok || hit.SnapshotID != v {
		t.Fatal("поиск", err)
	}
}
