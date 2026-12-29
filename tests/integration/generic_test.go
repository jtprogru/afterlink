//go:build slice && !pgapp

package integration_test

import (
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/jtprogru/afterlink/internal/search"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

func TestSQLiteGenericArticleEndToEnd(t *testing.T) {
	f := install(t)
	const raw = "https://notes.example/posts/storage"
	const feed = "https://notes.example/feed"
	const other = "https://news.example/atom"
	for i, u := range []string{feed, other} {
		f.post("/sources", url.Values{"name": {[]string{"Блог", "Агрегатор"}[i]}, "host": {"notes.example"}, "home_url": {"https://notes.example/posts/"}, "path_prefix": {"/posts/"}, "feed_url": {u}, "interval_minutes": {"30"}})
		f.subscription(i+1, "enable")
		f.poll(rss(u))
		f.ms.Add(7000)
	}
	f.poll(rss(feed, raw+"#backup"))
	f.ms.Add(7000)
	f.poll(response{url: other, status: 200, mime: "application/atom+xml", body: `<feed xmlns="http://www.w3.org/2005/Atom"><entry><link href="https://NOTES.example/posts/storage"/><content>Не локальная копия</content></entry></feed>`})
	a, err := source.Resolve(raw)
	check(t, err)
	f.expect(`SELECT count(*)=1 FROM discoveries WHERE identity=? AND article_id IS NULL`, store.ArticleIdentity(a))
	f.expect(`SELECT count(*)=2 FROM discovery_origins WHERE discovery_id=1`)
	f.expect(`SELECT count(*)=0 FROM articles`)
	f.contains(f.get("/inbox", 200), "Блог", "Агрегатор", "notes.example")
	f.post("/inbox/1/save", url.Values{"decision": {"new"}})
	f.post("/articles", url.Values{"url": {raw + "#again"}})
	req := httptest.NewRequestWithContext(t.Context(), "POST", "/api/v1/articles", strings.NewReader(raw))
	req.Host, req.RemoteAddr = host, "127.0.0.1:1234"
	req.Header.Set("Content-Type", "text/uri-list")
	req.Header.Set("Afterlink-Allow-Generic", "1")
	w := httptest.NewRecorder()
	f.handler.ServeHTTP(w, req)
	f.status(w, 200)
	f.contains(w.Body.String(), `"existing":1`, string(a.ArticleID()))
	f.expect(`SELECT count(*)=1 AND max(seq)=1 FROM articles`)
	f.expect(`SELECT count(*)=0 FROM jobs`)
	if f.calls != 4 {
		t.Fatalf("до обработки допустимы только четыре запроса лент, получено %d", f.calls)
	}
	const tail = "проверка восстановления"
	const image = "https://media1.tenor.com/m/demo/matrix-upload.gif"
	const gif = "GIF89a\x01\x00\x01\x00\x80\x00\x00\x00\x00\x00\xff\xff\xff,\x00\x00\x00\x00\x01\x00\x01\x00\x00\x02\x02D\x01\x00;"
	const page = `<link rel="canonical" href="/posts/storage"><article><h1>Копии</h1><p>Хранение резервных копий на том же диске не поможет при его поломке. Важно сохранить ещё одну копию на другом носителе.</p><h2>Проверка</h2><center><img src="` + image + `"></center><pre><code class="language-go"><span>if</span> a &lt; b {
    check()
}</code></pre><p>Чтобы заранее заметить повреждение данных, разверните архив в отдельном каталоге. В конце работы нужна проверка восстановления.</p></article>`
	card := "/articles/" + string(a.ArticleID())
	f.ms.Add(7000)
	f.job(card, "process")
	f.once(response{url: raw, status: 200, mime: "text/html", body: page}, response{url: image, status: 200, mime: "image/gif", body: gif})
	f.job(card, "images")
	f.once() // Дозагрузка не запрашивает уже сохранённое изображение.
	f.restart()
	f.job(card, "rebuild")
	f.once()
	reader := f.get(card+"/read", 200)
	f.contains(reader, tail, "<pre", "<code", "a &lt; b {\n    check()\n}")
	asset := f.attribute(reader, "img", "src", card+"/assets/", "")
	if strings.Contains(reader, "tenor.com") || f.get(asset, 200) != gif {
		t.Fatal("иллюстрация недоступна локально")
	}
	f.contains(f.get(card+"/files/md", 200), tail, "```go\nif a < b {\n    check()\n}\n```", image)
	if f.get(card+"/files/html", 200) != page || f.calls != 6 {
		t.Fatal("подмена снимка или лишний запрос")
	}
	_, err = search.Rebuild(t.Context(), f.Store)
	check(t, err)
	got, err := search.Find(t.Context(), f.Store, url.Values{"q": {tail}, "site": {a.Adapter}})
	check(t, err)
	if len(got.Hits) != 1 || got.Hits[0].ID != a.ArticleID() {
		t.Fatal("не найден конец статьи")
	}
}
