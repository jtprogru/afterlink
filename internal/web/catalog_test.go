package web

import (
	"fmt"
	"html"
	"net/url"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

const habrBusinessURL = "https://business.habr.com/ru/publications/620/"

func TestCatalogManualForm(t *testing.T) {
	s, r := catalogServer(t)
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
	a := catalogAddress(t, 42)
	post([]string{a.URL, a.URL}, 422)
	post([]string{""}, 422)
	const card = "/articles/a23f9f9bad78e2ac1d59ee8a98e38c532b4811b7a6df73296e6944621bb22a52"
	r.expect([]source.Address{a}, true)
	if path := post([]string{a.URL}, 303); path != card {
		t.Fatal(path)
	}
	a.URL = "https://habr.com/en/companies/acme/articles/42/"
	r.expect([]source.Address{a}, false)
	if path := post([]string{"https://habr.com/en/companies/acme/articles/00042?ref=test#section"}, 303); path != card {
		t.Fatal(path)
	}
	business := source.Address{Adapter: "business.habr.com", ExternalKey: "620", URL: habrBusinessURL}
	r.expect([]source.Address{business}, true)
	if path := post([]string{habrBusinessURL}, 303); path != "/articles/"+string(business.ArticleID()) {
		t.Fatal(path)
	}
}

func TestCatalogLinks(t *testing.T) {
	s, r := catalogServer(t)
	get := func(path string, status int) string {
		return coreResponse(t, s, coreRequest("GET", path, nil), status).Body.String()
	}
	for _, path := range []string{"/catalog?missing=0", "/catalog?manual_html=0", "/catalog?site=other.test", "/catalog?year=0000", "/catalog?subscription_id=0", "/collection?collection=1", "/?another=1"} {
		get(path, 422)
	}
	get("/catalog?page=2", 404)
	get("/collection", 200)
	const topic = `Код & C++`
	rows := catalogRows(t, 13)
	for i := range rows {
		rows[i].Author, rows[i].Hubs = "Анна", []string{topic}
	}
	rows[12].Author = "Ира"
	r.snapshot.Articles = rows
	id := rows[0].ID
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
	r.snapshot.Subscriptions = []store.LibrarySubscription{{ID: 7, Name: "Блог"}}
	rows[0].Status, rows[0].HasError = "check", true
	rows[0].Subscriptions = r.snapshot.Subscriptions
	body = get("/catalog?attention=1&subscription_id=7", 200)
	if !strings.Contains(body, "Блог") || !strings.Contains(body, string(id)) || !strings.Contains(body, "Найдено 1 из 13") || !strings.Contains(body, `id="count-errors">1`) {
		t.Fatal("missing provenance or attention counts")
	}
	if body = get("/catalog?topic=Missing", 200); !strings.Contains(body, "Нет статей по заданным условиям") || !strings.Contains(body, `value="Missing" selected`) {
		t.Fatal("missing topic disappeared")
	}
}

func TestCatalogDashboardBounded(t *testing.T) {
	s, r := catalogServer(t)
	r.snapshot.Articles = catalogRows(t, 5000)
	for i := range r.snapshot.Articles {
		a := &r.snapshot.Articles[i]
		a.Author, a.PublishedAt = fmt.Sprintf("Автор %d", a.Seq), "2010-05-01T12:00:00Z"
		a.Hubs, a.Labels = []string{fmt.Sprintf("Тема %d", a.Seq%20)}, []string{fmt.Sprintf("Тип %d", a.Seq%10)}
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
}

func TestCatalogCollectionAfterDamage(t *testing.T) {
	s, db, path := cardServer(t, cardURL)
	id := db.card.ID
	get := func(path string, status int) string {
		t.Helper()
		return coreResponse(t, s, coreRequest("GET", path, nil), status).Body.String()
	}
	db.library.Articles = []store.LibraryRow{{
		ID: id, Seq: 1, Adapter: "habr.com", HTMLID: 1, Status: "html",
		Metadata: source.Metadata{Title: "Пример", Author: "Автор", Complexity: "Средний"},
	}}
	row := &db.library.Articles[0]
	if body := get("/", 200); !strings.Contains(body, `id="count-saved">1`) || !strings.Contains(body, "Из браузера: 0") || strings.Contains(body, "data-suggestion=") {
		t.Fatal("HTML checkpoint counted as saved pair")
	}
	v := db.savedPair("Пример", cardHTML, "# Пример")
	row.Status, row.MDID, row.Manual = "saved", v.MD.ID, true
	db.readErr = store.ErrInvalid
	target := "/collection?collection=" + string(id)
	if body := get("/?suggestion="+string(id), 200); !strings.Contains(body, `data-suggestion="`+string(id)+`"`) || !strings.Contains(body, "Из браузера: 1") || strings.Contains(body, `id="another"`) {
		t.Fatal("dashboard must use metadata only")
	}
	if body := get("/collection?first="+string(id), 200); !strings.Contains(body, withReturn(path+"/read", target)) || !strings.Contains(body, `name="return" value="`+target+`"`) {
		t.Fatal("missing fixed draw context")
	}
	if obs := actionResult(t, s, coreRequest("GET", path+"/read", nil), 409); obs.Reason != "artifact_damaged" || obs.SnapshotID != v.ID {
		t.Fatal("нет сообщения о повреждённом файле снимка", obs)
	}
	// В установленном приложении GET не помечает повреждение: это отдельный ответ Library.
	row.Status = "check"
	if body := get(target, 200); !strings.Contains(body, "В этой подборке нет статей") || strings.Contains(body, path+"/read") {
		t.Fatal("damaged pair still suggested")
	}
	if body := get("/catalog?attention=1", 200); !strings.Contains(body, `id="article-`+string(id)+`"`) || strings.Contains(body, `id="read-`) {
		t.Fatal("damaged pair must be visible but unreadable")
	}
}

func TestCatalogMissingCopy(t *testing.T) {
	s, r := catalogServer(t)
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
