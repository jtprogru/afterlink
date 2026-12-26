package web

import (
	"context"
	"database/sql"
	"fmt"
	"html"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/jtprogru/afterlink/internal/archive"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

func TestCatalogManualForm(t *testing.T) {
	s, db := coreServer(t)
	cookie, csrf, _ := coreSession(t, s)
	post := func(raw []string, status int) string {
		form := url.Values{"url": raw, "csrf": {csrf}}
		req := coreRequest("POST", "/articles", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.AddCookie(cookie)
		w := coreResponse(t, s, req, status)
		if status == 422 {
			return w.Body.String()
		}
		return w.Header().Get("Location")
	}
	bad := `"><img src="https://outside.invalid">`
	if body := post([]string{bad}, 422); strings.Contains(body, "<img") || !strings.Contains(html.UnescapeString(body), bad) || !strings.Contains(body, `aria-invalid="true"`) {
		t.Fatal("invalid input not preserved safely")
	}
	valid := "https://habr.com/ru/articles/42/"
	post([]string{valid, valid}, 422)
	post([]string{""}, 422)
	for _, raw := range []string{valid, "https://habr.com/en/companies/acme/articles/00042?ref=test#section"} {
		if path := post([]string{raw}, 303); path != "/articles/a23f9f9bad78e2ac1d59ee8a98e38c532b4811b7a6df73296e6944621bb22a52" {
			t.Fatal(path)
		}
	}
	var n int
	if err := db.DB.QueryRow(`SELECT count(*) FROM articles WHERE status='waiting' AND seq=1 AND NOT EXISTS(SELECT 1 FROM jobs)`).Scan(&n); err != nil || n != 1 {
		t.Fatal(n, err)
	}
}

func TestCatalogLinks(t *testing.T) {
	s, db := coreServer(t)
	get := func(path string, status int) string {
		return coreResponse(t, s, coreRequest("GET", path, nil), status).Body.String()
	}
	for _, path := range []string{"/catalog?missing=1", "/catalog?manual_html=0", "/catalog?site=other.test", "/catalog?year=0000", "/catalog?subscription_id=0", "/collection?collection=1", "/?another=1"} {
		get(path, 422)
	}
	get("/catalog?page=2", 404)
	get("/collection", 200)
	const topic = `Код & C++`
	var id source.ArticleID
	err := db.Write(t.Context(), func(tx *sql.Tx) error {
		for i := 1; i <= 13; i++ {
			a, err := source.Resolve(fmt.Sprintf("https://habr.com/ru/articles/%d/", i))
			if err != nil {
				return err
			}
			m := source.Metadata{Title: fmt.Sprintf("Тест %d", i), Author: "Анна", Hubs: []string{topic}}
			if i == 1 {
				m.Author = "Ира"
			}
			id, _, err = store.AddArticleTx(t.Context(), tx, a, "manual", m, 1)
			if err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`href="https://habr.com/ru/articles/13/"`, `action="/articles/` + string(id) + `/jobs"`, `name="mode" value="process"`} {
		if !strings.Contains(get("/catalog", 200), want) {
			t.Errorf("нет действия каталога: %s", want)
		}
	}
	path := "/catalog?size=10&author=" + url.QueryEscape("Анна") + "&topic=" + url.QueryEscape(topic) + "&page=3"
	body := get(path, 200)
	if !strings.Contains(body, "Показано 11–12 из 12") || strings.Count(body, `class="pager"`) != 2 || strings.Count(body, `id="article-`) != 2 {
		t.Fatal("wrong page")
	}
	link := regexp.MustCompile(`id="article-[0-9a-f]{64}" href="([^"]+)"`).FindStringSubmatch(body)
	if len(link) != 2 {
		t.Fatal("missing link")
	}
	card, err := url.Parse(html.UnescapeString(link[1]))
	if err != nil {
		t.Fatal(err)
	}
	back, err := url.Parse(card.Query().Get("return"))
	if err != nil || back.Path != "/catalog" || back.Query().Get("page") != "2" || back.Query().Get("topic") != topic {
		t.Fatal(back, err)
	}
	if _, err = db.Writer.Exec(`UPDATE articles SET status='check', error='Сбой' WHERE seq=13;
 INSERT INTO sources(source_id,name,home_url) VALUES(1,'Блог','https://habr.com/');
 INSERT INTO feeds(feed_id,url) VALUES(1,'https://habr.com/rss');
 INSERT INTO subscriptions(subscription_id,source_id,feed_id,state) VALUES(7,1,1,'retired');
 INSERT INTO feed_keys VALUES(1,'a','digest');
 INSERT INTO discoveries(discovery_id,identity,url,first_seen_at,last_seen_at,article_id) SELECT 1,'article:'||adapter||':'||external_key,url,1,1,id FROM articles WHERE seq=13;
 INSERT INTO discovery_origins VALUES(1,7,1,'a',1,1);`); err != nil {
		t.Fatal(err)
	}
	body = get("/catalog?attention=1&subscription_id=7", 200)
	if !strings.Contains(body, "Блог") || !strings.Contains(body, string(id)) || !strings.Contains(body, "Найдено 1 из 13") || !strings.Contains(body, `id="count-errors">1`) {
		t.Fatal("missing provenance or attention counts")
	}
	if body = get("/catalog?topic=Missing", 200); !strings.Contains(body, "Нет статей по заданным условиям") || !strings.Contains(body, `value="Missing" selected`) {
		t.Fatal("missing topic disappeared")
	}
}

func TestCatalogDashboardBounded(t *testing.T) {
	s, db := coreServer(t)
	ctx := t.Context()
	for start := 1; start <= 5000; start += 250 {
		err := db.Write(ctx, func(tx *sql.Tx) error {
			for i := start; i < start+250; i++ {
				a, err := source.Resolve(fmt.Sprintf("https://habr.com/ru/articles/%d/", i))
				if err != nil {
					return err
				}
				m := source.Metadata{Title: fmt.Sprintf("Статья %d", i), Author: fmt.Sprintf("Автор %d", i), PublishedAt: "2010-05-01T12:00:00Z", Hubs: []string{fmt.Sprintf("Тема %d", i%20)}, Labels: []string{fmt.Sprintf("Тип %d", i%10)}}
				if _, _, err = store.AddArticleTx(ctx, tx, a, "manual", m, 1); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	start := time.Now()
	w := coreResponse(t, s, coreRequest("GET", "/", nil), 200)
	elapsed := time.Since(start)
	runtime.ReadMemStats(&after)
	t.Logf("5000 articles: GET / in %v, %d bytes allocated, %d response bytes", elapsed, after.TotalAlloc-before.TotalAlloc, w.Body.Len())
	body := w.Body.String()
	if len(body) >= 50000 || !strings.Contains(body, `id="count-total">5000`) || strings.Count(body, `class="bar"`) != 9 || strings.Contains(body, "<table") || strings.Contains(body, "Автор 999") {
		t.Fatal("unbounded or incomplete dashboard")
	}
	var n int
	if err := db.DB.QueryRow(`SELECT count(*) FROM jobs`).Scan(&n); err != nil || n != 0 {
		t.Fatal(n, err)
	}
}

func TestCatalogCollectionAfterDamage(t *testing.T) {
	s, db, id, path := cardFixture(t)
	ctx := t.Context()
	get := func(path string, status int) string {
		t.Helper()
		return coreResponse(t, s, coreRequest("GET", path, nil), status).Body.String()
	}
	h, err := archive.Put(ctx, db.Dir, id, "html", "manual", []byte(cardHTML))
	if err != nil {
		t.Fatal(err)
	}
	if err = db.EnqueueBrowser(ctx, h, 1); err != nil {
		t.Fatal(err)
	}
	j, err := db.Claim(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	h.ID = j.HTMLID
	m := source.Metadata{Title: "Пример", Author: "Автор", Complexity: "Средний"}
	if err = db.Checkpoint(ctx, &j, h, m, nil); err != nil {
		t.Fatal(err)
	}
	if body := get("/", 200); !strings.Contains(body, `id="count-saved">1`) || !strings.Contains(body, "Из браузера: 0") || strings.Contains(body, "data-suggestion=") {
		t.Fatal("HTML checkpoint counted as saved pair")
	}
	md, err := archive.Put(ctx, db.Dir, id, "md", "", []byte("# Пример"))
	if err != nil {
		t.Fatal(err)
	}
	if err = db.Publish(ctx, j, md, m, "", nil); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(db.Dir, h.Key), []byte("broken"), 0600); err != nil {
		t.Fatal(err)
	}
	target := "/collection?collection=" + string(id)
	if body := get("/?suggestion="+string(id), 200); !strings.Contains(body, `data-suggestion="`+string(id)+`"`) || !strings.Contains(body, "Из браузера: 1") || strings.Contains(body, `id="another"`) {
		t.Fatal("dashboard must use metadata only")
	}
	if body := get("/collection?first="+string(id), 200); !strings.Contains(body, withReturn(path+"/read", target)) || !strings.Contains(body, `name="return" value="`+target+`"`) {
		t.Fatal("missing fixed draw context")
	}
	get(path+"/read", 409)
	if body := get(target, 200); !strings.Contains(body, "Пока нет готовых статей") {
		t.Fatal("damaged pair still suggested")
	}
	if body := get("/catalog?attention=1", 200); !strings.Contains(body, `id="article-`+string(id)+`"`) || strings.Contains(body, `id="read-`) {
		t.Fatal("damaged pair must be visible but unreadable")
	}
}

type catalogReader struct {
	Reader
	snapshot store.Library
}

func (r *catalogReader) Library(context.Context) (store.Library, error) { return r.snapshot, nil }

func TestCatalogMissingCopy(t *testing.T) {
	_, db := coreServer(t)
	r := &catalogReader{Reader: localReader{db}}
	s, err := newServer(r, coreHost)
	if err != nil {
		t.Fatal(err)
	}
	s.intake, s.direct, s.installed = db, &directFeedSpy{}, true
	s.catalogRoutes(s.mux)
	get := func(path string, want ...string) string {
		t.Helper()
		body := coreResponse(t, s, coreRequest("GET", path, nil), 200).Body.String()
		for _, text := range want {
			if !strings.Contains(body, text) {
				t.Errorf("%s: нет %q", path, text)
			}
		}
		return body
	}
	for _, path := range []string{"/catalog?missing=0", "/catalog?missing=1&missing=1"} {
		coreResponse(t, s, coreRequest("GET", path, nil), 422)
	}
	r.snapshot.Subscriptions = []store.LibrarySubscription{{ID: 7, Name: "Лента"}}
	for i := 11; i > 0; i-- {
		r.snapshot.Articles = append(r.snapshot.Articles, store.LibraryRow{
			Seq: int64(i), ID: source.ArticleID(fmt.Sprintf("%064x", i)), Adapter: "habr.com", Subscriptions: r.snapshot.Subscriptions,
			Status: "waiting", MissingCopy: true, Unavailable: true, HasError: true,
		})
	}
	for _, path := range []string{"/", "/catalog"} {
		body := get(path, `id="count-total">0`, `id="count-errors">0`, `href="/catalog?missing=1">Недоступны без копии: 11`)
		if strings.Contains(body, "пока нет статей") || strings.Contains(body, "Статья №") {
			t.Errorf("%s: отложенные ссылки приняты за пустую библиотеку или попали в рабочую выборку", path)
		}
	}
	get("/", `href="/catalog?unavailable=1">Все недоступные оригиналы: 11`)
	const path = "/catalog?missing=1&page=2&size=10&subscription_id=7"
	id := string(r.snapshot.Articles[10].ID)
	body := get(path, "<h1>Недоступны без копии</h1>", `href="/catalog">Вернуться в каталог`, `type="hidden" name="missing" value="1"`,
		`href="/catalog?size=10&amp;subscription_id=7#articles" aria-label="Снять: Недоступны без копии"`,
		`href="/catalog?missing=1&amp;size=10&amp;status=errors&amp;subscription_id=7"`,
		`href="/catalog?missing=1&amp;page=1&amp;size=10&amp;subscription_id=7#articles"`, withReturn("/articles/"+id, path),
		"Показано 11–11 из 11", "Статья №1", "Недоступна без копии", "Нет локальной копии", `id="count-errors">11`, `id="count-waiting">11`)
	if strings.Count(body, `name="missing"`) != 3 || strings.Contains(body, `class="badge waiting"`) || strings.Count(body, `class="badge `) != 1 {
		t.Error("неверные формы фильтра и перехода по номеру или лишние плашки")
	}
	restored := &r.snapshot.Articles[10]
	restored.MissingCopy, restored.Active = false, "queued"
	get(path, "Показано 1–10 из 10", `page%3D1`)
	get("/catalog", `id="article-`+id+`"`, `class="badge queued">В очереди`)
	restored.Active, restored.HasError, restored.Manual = "", false, true
	restored.Status, restored.HTMLID, restored.MDID = "saved", 1, 2
	get("/catalog?status=errors&unavailable=1", "Найдено 10 из 11", `id="count-saved">1`, `id="count-errors">10`)
	get("/catalog?unavailable=1", `id="article-`+id+`"`, `id="read-`+id+`"`, "Из браузера", "Недоступна без копии")
	get("/catalog", `id="count-total">1`, `id="read-`+id+`"`)
	body = get("/?suggestion="+id, "Локально: 1 из 1 (100%)", "Недоступны без копии: 10", "Все недоступные оригиналы: 11", `/articles/`+id)
	if strings.Contains(body, `data-suggestion=`) || strings.Contains(get("/collection?collection="+id), "/articles/"+id) {
		t.Fatal("статья с недоступным оригиналом попала в рекомендации")
	}
}
