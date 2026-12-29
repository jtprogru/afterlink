//go:build slice && !pgapp

package integration_test

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jtprogru/afterlink/internal/feeds"
	"github.com/jtprogru/afterlink/internal/httpclient"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

const (
	aURL       = "https://habr.com/ru/articles/41/"
	bURL       = "https://habr.com/ru/articles/42/"
	bID        = "a23f9f9bad78e2ac1d59ee8a98e38c532b4811b7a6df73296e6944621bb22a52"
	bCard      = "/articles/" + bID
	mediumURL  = "https://medium.com/p/a1b2c3d4e5f6"
	rssURL     = "https://habr.com/ru/rss/articles/?fl=ru"
	atomURL    = "https://habr.com/en/atom"
	blogsURL   = "https://news.example/path-marker/rss?user=query-marker"
	mediumFeed = "https://medium.com/feed"
	blog1      = "https://one.reddit.com/team/post"
	blog2      = "https://two.reddit.com/team/post"
	oldPhrase  = "свежесть показателей"
)

func page(id, title, text, picture string) string {
	if picture != "" {
		picture = `<img alt="Схема" src="` + picture + `">`
	}
	return `<article data-article-id="` + id + `"><h1>` + title + `</h1><div id="post-content-body"><h2>Проверка</h2><p>` + text + `</p>` + picture + `</div></article>`
}

func (f *installation) job(card, mode string) {
	f.Helper()
	f.post(card+"/jobs", url.Values{"mode": {mode}})
}

func (f *installation) illustrated(raw, title, text string) store.Snapshot {
	f.Helper()
	addr, err := source.Resolve(raw)
	check(f.T, err)
	card := "/articles/" + string(addr.ArticleID())
	id := addr.ExternalKey
	src := "https://habrastorage.org/files/" + id + ".png"
	var pngData bytes.Buffer
	img := image.NewGray(image.Rect(0, 0, 1, 1))
	img.SetGray(0, 0, color.Gray{Y: id[len(id)-1]})
	check(f.T, png.Encode(&pngData, img))
	body := page(id, title, text, src)
	f.once(response{url: raw, status: 200, mime: "text/html", body: body}, response{url: src, status: 200, mime: "image/png", body: pngData.String()})
	snap, err := store.GetSnapshot(f.Context(), f.DB, addr.ArticleID(), 0)
	check(f.T, err)
	reader := f.get(card+"/read", 200)
	f.contains(reader, title, text)
	asset := f.attribute(reader, "img", "src", card+"/assets/", "")
	if f.get(asset, 200) != pngData.String() || f.get(card+"/files/html", 200) != body {
		f.Fatal("подмена локальной копии")
	}
	md := f.get(card+"/files/md", 200)
	f.contains(md, text)
	if snap.HTML.Size != int64(len(body)) || snap.MD.Size != int64(len(md)) || snap.HTML.HTMLOrigin != "auto" {
		f.Fatal("неверная опись архива")
	}
	return snap
}

func TestSQLiteAfterlinkEndToEnd(t *testing.T) {
	if instance := os.Getenv(interruptInstance); instance != "" {
		commitWithoutNotify(t, instance)
		return
	}
	t.Run("ОтказБезЗаписи", refusedRoots)
	f := install(t)
	for _, path := range []string{"/healthz", "/catalog", "/processing", "/sources", "/inbox", "/search"} {
		f.get(path, 200)
	}
	f.expect(`SELECT (SELECT count(*) FROM articles)+(SELECT count(*) FROM snapshots)+(SELECT count(*) FROM jobs)+(SELECT count(*) FROM feeds)+(SELECT count(*) FROM discoveries)=0`)
	objects, err := os.ReadDir(filepath.Join(f.Dir, "objects"))
	check(t, err)
	if len(objects) != 0 {
		t.Fatal("непустой архив")
	}
	aCard := f.post("/articles", url.Values{"url": {aURL}})
	f.expect(`SELECT count(*)=0 FROM jobs`)
	f.job(aCard, "process")
	f.once(response{url: aURL, status: 503})
	f.expect(`SELECT count(*)=1 FROM jobs WHERE state='retry_wait' AND attempts=1 AND next_at=6000`)
	f.restart()
	f.ms.Store(5900)
	f.once()
	f.ms.Store(6000)
	a := f.illustrated(aURL, "Первая статья", "Архив работает автономно")
	f.expect(`SELECT state='succeeded' AND attempts=2 FROM jobs WHERE id=?`, a.JobID)
	f.ms.Store(20000)
	f.post("/processing/schedule", url.Values{"period": {"1"}, "zone": {"UTC"}, "cap": {"1"}})
	f.expect(`SELECT boundary=1 AND cursor=1 AND next_at=80000 FROM schedules`)
	f.discover(a)
	f.schedule()
	f.throttle(aCard, a)
	b := f.illustrated(bURL, "Вторая статья", oldPhrase)
	f.once(response{url: mediumURL, status: 200, mime: "text/html", body: `<link rel="canonical" href="` + mediumURL + `"><article><section><h1>Третий текст</h1><p>Другой сайт</p></section></article>`})
	f.expect(`SELECT count(*)=3 FROM articles WHERE status='saved'`)
	if _, err := os.Stat(filepath.Join(f.Dir, "search.sqlite3")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("индекс до явной сборки", err)
	}
	f.versions(b)
	f.restoreColdCopy()
	f.history(a, b)
	status, err := f.Status(t.Context())
	check(t, err)
	t.Logf("Итоги: %s GET=%d", status, f.calls)
}

func rss(raw string, links ...string) response {
	var xml strings.Builder
	xml.WriteString(`<rss version="2.0"><channel>`)
	for _, link := range links {
		title := "Новая запись"
		if link == aURL {
			title = "Чужой заголовок"
		}
		if strings.HasPrefix(link, bURL) {
			title = "Вторая статья"
		}
		fmt.Fprintf(&xml, `<item><title>%s</title><link>%s</link></item>`, title, link)
	}
	xml.WriteString(`</channel></rss>`)
	return response{url: raw, status: 200, mime: "application/rss+xml", body: xml.String()}
}

func issue() response {
	r := rss(rssURL, aURL, bURL, bURL+"?ref=test", "https://habr.com/ru/articles/40/")
	r.etag = `"second"`
	return r
}

func atom(id string) response {
	return response{url: atomURL, status: 200, mime: "application/atom+xml", body: `<feed xmlns="http://www.w3.org/2005/Atom"><entry><id>` + id + `</id><title>Статья</title><link href="https://habr.com/en/articles/` + id + `/"/></entry></feed>`}
}

func (f *installation) subscription(id int, action string) {
	f.Helper()
	revision := f.number(`SELECT revision FROM feeds JOIN subscriptions USING(feed_id) WHERE subscription_id=?`, id)
	f.post(fmt.Sprintf("/subscriptions/%d/%s", id, action), url.Values{"revision": {fmt.Sprint(revision)}})
}

func (f *installation) poll(r response) {
	f.Helper()
	id := f.number(`SELECT feed_id FROM feeds WHERE url=?`, r.url)
	revision := f.number(`SELECT revision FROM feeds WHERE feed_id=?`, id)
	f.pending = []response{r}
	f.post(fmt.Sprintf("/feeds/%d/poll", id), url.Values{"revision": {fmt.Sprint(revision)}, "confirm": {"1"}})
	f.consumed()
}

func (f *installation) discover(a store.Snapshot) {
	ctx := f.Context()
	before, err := f.Processing(ctx, 0, f.ms.Load())
	check(f.T, err)
	for _, s := range []struct{ name, host, prefix, feed string }{
		{"Раздел 1", "habr.com", "/ru/", rssURL},
		{"Раздел 2", "habr.com", "/en/", atomURL},
		{"Блог 1", "one.reddit.com", "/team/", blogsURL},
		{"Блог 2", "two.reddit.com", "/team/", blogsURL},
		{"Другая площадка", "medium.com", "/", mediumFeed},
		{"Выключена", "off.example", "/", "https://off.example/rss"},
	} {
		f.post("/sources", url.Values{"name": {s.name}, "host": {s.host}, "home_url": {"https://" + s.host + s.prefix}, "path_prefix": {s.prefix}, "feed_url": {s.feed}, "interval_minutes": {"30"}})
	}
	f.expect(`SELECT count(*)=5 FROM feeds`)
	if body := f.get("/sources", 200); strings.Contains(body, "path-marker") || strings.Contains(body, "query-marker") {
		f.Fatal("адрес ленты отражён в списке")
	}
	check(f.T, feeds.PollDue(ctx, f.Store, f.client, io.Discard))
	for _, id := range []int{3, 4} {
		f.subscription(id, "enable")
	}
	f.pending = []response{rss(blogsURL, "https://one.reddit.com/team/old", "https://two.reddit.com/team/old")}
	check(f.T, feeds.PollDue(ctx, f.Store, f.client, io.Discard))
	f.consumed()
	for _, id := range []int{1, 2, 5} {
		f.subscription(id, "enable")
	}
	f.expect(`SELECT count(*)=3 FROM subscriptions WHERE state='priming'`)
	f.poll(rss(rssURL, "https://habr.com/ru/articles/40/"))
	f.poll(rss(mediumFeed, "https://medium.com/p/aaaaaaaaaaaa"))
	f.ms.Store(27000)
	f.poll(atom("39"))
	f.expect(`SELECT count(*)=5 FROM subscriptions WHERE state='active' AND baseline_at IS NOT NULL`)
	f.expect(`SELECT last_attempt_at IS NULL AND attempts=0 FROM feeds WHERE url='https://off.example/rss'`)
	f.expect(`SELECT count(*)=5 FROM subscription_seen`)
	f.expect(`SELECT count(*)=0 FROM discoveries`)
	f.expect(`SELECT count(*)=1 FROM articles`)
	f.ms.Store(34000)
	f.poll(issue())
	f.poll(rss(blogsURL, blog1, blog2))
	f.ms.Store(41000)
	f.poll(atom("42"))
	f.expect(`SELECT count(*)=4 FROM discoveries`)
	aAddr, err := source.Resolve(aURL)
	check(f.T, err)
	bAddr, err := source.Resolve(bURL)
	check(f.T, err)
	f.expect(`SELECT count(DISTINCT subscription_id)=2 FROM discovery_origins JOIN discoveries USING(discovery_id) WHERE identity=?`, store.ArticleIdentity(bAddr))
	f.expect(`SELECT article_id=? FROM discoveries WHERE identity=?`, a.ArticleID, store.ArticleIdentity(aAddr))
	inbox := f.get("/inbox", 200)
	for _, link := range []string{blog1, blog2} {
		f.attribute(inbox, "a", "href", link, "")
		id := f.number(`SELECT discovery_id FROM discoveries WHERE url=? AND article_id IS NULL`, link)
		f.status(f.form(fmt.Sprintf("/inbox/%d/save", id), url.Values{"decision": {"new"}}), 422)
	}
	b := f.number(`SELECT discovery_id FROM discoveries WHERE identity=? AND article_id IS NULL`, store.ArticleIdentity(bAddr))
	path := fmt.Sprintf("/inbox/%d/", b)
	f.post(path+"skip", url.Values{"decision": {"new"}})
	f.ms.Store(48000)
	f.poll(response{url: rssURL, status: 304, conditional: `"second"`})
	f.expect(`SELECT last_success_at=48000 AND etag='"second"' FROM feeds WHERE url=?`, rssURL)
	f.expect(`SELECT last_seen_at=41000 FROM discoveries WHERE discovery_id=?`, b)
	f.restart()
	f.ms.Store(55000)
	duplicate := issue()
	duplicate.conditional = duplicate.etag
	duplicate.body = strings.Replace(duplicate.body, "<link>"+bURL+"</link>", "<guid>replacement</guid><link>"+bURL+"</link>", 1)
	f.poll(duplicate)
	f.expect(`SELECT count(*)=2 AND count(DISTINCT feed_id)=2 FROM discovery_origins WHERE discovery_id=?`, b)
	f.expect(`SELECT decision='skipped' AND article_id IS NULL FROM discoveries WHERE discovery_id=?`, b)
	f.expect(`SELECT count(*)=1 AND max(seq)=1 FROM articles`)
	f.expect(`SELECT count(*)=1 FROM jobs`)
	f.expect(`SELECT title='Первая статья' AND url=? AND seq=1 AND current_snapshot_id=? AND updated_at=? AND html_origin='auto' FROM library WHERE id=?`, aURL, a.ID, a.CreatedAt, a.ArticleID)
	f.expect(`SELECT sum(size)=? FROM artifacts WHERE article_id=? AND kind!='img'`, a.HTML.Size+a.MD.Size, a.ArticleID)
	after, err := f.Processing(ctx, 0, f.ms.Load())
	check(f.T, err)
	if before.Preview.Count != after.Preview.Count || before.Preview.Fingerprint != after.Preview.Fingerprint {
		f.Fatal("ленты изменили расчёт партии")
	}
	f.post(path+"restore", url.Values{"decision": {"skipped"}})
	start := make(chan struct{})
	results := make(chan *httptest.ResponseRecorder, 2)
	go func() { <-start; results <- f.form(path+"save", url.Values{"decision": {"new"}}) }()
	go func() { <-start; results <- f.form("/articles", url.Values{"url": {bURL + "?ref=manual"}}) }()
	close(start)
	first, second := <-results, <-results
	f.status(first, 303)
	f.status(second, 303)
	f.post(path+"save", url.Values{"decision": {"new"}})
	f.expect(`SELECT count(*)=2 AND max(seq)=2 FROM articles`)
	f.expect(`SELECT seq=2 AND status='waiting' AND NOT busy FROM library WHERE id=?`, bID)
	f.expect(`SELECT article_id=? FROM discoveries WHERE discovery_id=?`, bID, b)
	f.contains(f.get("/inbox?state=saved", 200), bCard)
	f.expect(`SELECT count(*)=1 FROM jobs`)
}

func (f *installation) schedule() {
	f.ms.Store(80000)
	reason, err := f.Tick(f.Context(), f.ms.Load())
	check(f.T, err)
	if reason != "scheduled" {
		f.Fatal(reason)
	}
	batch := f.number(`SELECT batch_id FROM timer_runs WHERE scheduled_at=80000 AND first_seq=2 AND last_seq=2`)
	f.expect(`SELECT count(*)=1 AND min(article_id)=? FROM jobs WHERE batch_id=?`, bID, batch)
	path := fmt.Sprintf("/processing/batches/%d/", batch)
	f.post(path+"pause", nil)
	f.once()
	f.expect(`SELECT paused AND busy FROM library WHERE id=?`, bID)
	f.post(path+"resume", nil)
	f.expect(`SELECT NOT paused AND busy FROM library WHERE id=?`, bID)
	f.post(path+"stop", nil)
	f.expect(`SELECT state='cancelled' AND attempts=0 FROM jobs WHERE batch_id=?`, batch)
}

func (f *installation) throttle(aCard string, a store.Snapshot) {
	ctx := f.Context()
	f.ms.Store(100000)
	f.poll(response{url: rssURL, status: 429, conditional: `"second"`})
	f.expect(`SELECT reason='rate_limit' AND until=160000 FROM http_limits WHERE key='habr.com'`)
	f.expect(`SELECT count(*)=0 FROM library WHERE busy`)
	f.contains(f.get("/processing", 200), "HTTP 429", "habr.com", "00:02:40")
	preview := f.get("/processing?limit=1", 200)
	expected := f.attribute(preview, "input", "value", "", "expected")
	f.post("/processing/batches", url.Values{"mode": {"waiting"}, "limit": {"1"}, "expected": {expected}})
	f.expect(`SELECT count(*)=1 FROM jobs JOIN batches ON batch_id=batches.id WHERE kind='manual' AND article_id=? AND jobs.state='queued'`, bID)
	f.restart()
	f.ms.Store(150000)
	f.poll(rss(mediumFeed, mediumURL))
	f.expect(`SELECT count(*)=1 FROM discoveries WHERE url=? AND article_id IS NULL`, mediumURL)
	medium := f.post("/articles", url.Values{"url": {mediumURL}})
	f.expect(`SELECT count(*)=1 FROM discoveries JOIN articles ON articles.id=article_id WHERE discoveries.url=? AND seq=3 AND origin='manual' AND status='waiting'`, mediumURL)
	f.job(medium, "process")
	f.ms.Store(159500)
	f.once(response{url: mediumURL, status: 503})
	f.expect(`SELECT next_at=164500 AND attempts=1 FROM jobs WHERE state='retry_wait'`)
	f.contains(f.get("/processing", 200), "HTTP 429", "00:02:40", "00:02:44")
	f.job(aCard, "rebuild")
	f.once()
	f.expect(`SELECT current_snapshot_id!=? AND html_id=? AND status='saved' FROM library WHERE id=?`, a.ID, a.HTML.ID, a.ArticleID)
	f.once()
	addr, err := source.Resolve(bURL)
	check(f.T, err)
	resp, err := f.client.Get(ctx, httpclient.Request{Kind: "img", Address: addr, URL: "https://habrastorage.org/files/42.png", Attempt: 1, Authorize: func(context.Context, *sql.Tx, int64) error {
		return errors.New("изображение получило разрешение")
	}})
	check(f.T, err)
	if resp.Sent || resp.Until != 160000 {
		f.Fatal("изображение обошло запрет")
	}
	deferred, err := feeds.PollOne(ctx, f.Store, f.client, f.number(`SELECT feed_id FROM feeds WHERE url=?`, atomURL), f.number(`SELECT revision FROM feeds WHERE url=?`, atomURL))
	check(f.T, err)
	f.contains(deferred, "пауза HTTP до 1970-01-01T00:02:40Z")
	f.expect(`SELECT last_attempt_at=41000 FROM feeds WHERE url=?`, atomURL)
	f.ms.Store(160000)
	retry := issue()
	retry.conditional = retry.etag
	f.pending = []response{retry}
	check(f.T, feeds.PollDue(ctx, f.Store, f.client, io.Discard))
	f.consumed()
	f.expect(`SELECT count(*)=5 FROM discoveries`)
	f.expect(`SELECT reason='spacing' AND until=164200 FROM http_limits WHERE key='habr.com'`)
	f.once()
	if strings.Contains(f.get("/processing", 200), "HTTP 429") {
		f.Fatal("прошедшее ограничение не снято")
	}
	f.ms.Store(164199)
	f.once()
	f.expect(`SELECT sum(attempts)=0 FROM jobs WHERE article_id=?`, bID)
	f.ms.Store(164200)
}
