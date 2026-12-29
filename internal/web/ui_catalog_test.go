package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

func TestUICatalog(t *testing.T) {
	s, r := catalogServer(t)
	preview, err := NewReadOnly(r, coreHost)
	if err != nil {
		t.Fatal(err)
	}
	type item struct {
		ID, Title, Seq, Original string
		Published                *string
		Topics, Types            []string
		Subscriptions            []struct{ ID, Name string }
		Readable, CanProcess     bool
	}
	type result struct {
		Canonical            string
		Items, Recent, Older []item
		Suggestion           *item
		Missing              *int
		Heartbeat            json.RawMessage
		Online               *bool
		ExcludeUnavailable   bool
		Flags                []string
		Counts               map[string]int
		Groups               map[string][]json.RawMessage
		Sizes                []int
		Paging               struct {
			Page, Size int
			HasNext    bool
			Total      *int
		}
		Fields []catalogField
	}
	get := func(server http.Handler, path, screen string) result {
		t.Helper()
		w := coreResponse(t, server, coreRequest("GET", "/api/ui/v1/"+path, nil), 200)
		var body struct {
			Screen string
			Data   result
		}
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || body.Screen != screen {
			t.Fatalf("%s: screen=%q, err=%v", path, body.Screen, err)
		}
		if screen != "collection" && (string(body.Data.Heartbeat) != "null" || body.Data.Online == nil || *body.Data.Online) {
			t.Fatalf("%s: ожидаются Heartbeat=null и Online=false", path)
		}
		for _, forbidden := range []string{"private.invalid", `"HTMLID"`, `"Articles"`, `"Candidates"`} {
			if strings.Contains(w.Body.String(), forbidden) {
				t.Fatalf("%s: лишнее поле или непроверенный адрес: %s", path, forbidden)
			}
		}
		return body.Data
	}
	for _, path := range []string{"catalog?page=0", "catalog?size=20", "catalog?size=10&size=50", "catalog?missing=0", "collection?collection=bad"} {
		coreResponse(t, s, coreRequest("GET", "/api/ui/v1/"+path, nil), 422)
	}
	if d := get(s, "dashboard", "dashboard"); d.Recent == nil || d.Older == nil || d.Suggestion != nil || d.Missing == nil || *d.Missing != 0 {
		t.Fatal("пустой обзор", d)
	}
	if d := get(s, "collection", "collection"); d.Items == nil || len(d.Items) != 0 || !d.ExcludeUnavailable {
		t.Fatal("пустая подборка", d)
	}
	const large = 9007199254740993
	r.snapshot.Subscriptions = []store.LibrarySubscription{{ID: large, Name: "Лента"}}
	for n := 0; n < 13; n++ {
		r.snapshot.Articles = append(r.snapshot.Articles, store.LibraryRow{
			ID: source.ArticleID(fmt.Sprintf("%064x", n+1)), Seq: large - int64(n), Adapter: "habr.com", URL: "https://private.invalid/",
			Status: "saved", HTMLID: 1, MDID: 2, Metadata: source.Metadata{PublishedAt: "2010-03-01T00:01:00+09:00"},
		})
	}
	rows := r.snapshot.Articles
	for _, n := range []int{0, 1, 9, 10, 11, 13} {
		r.snapshot.Articles = rows[:n]
		seen := 0
		for page := 1; ; page++ {
			d := get(s, fmt.Sprintf("catalog?sort=published&size=10&page=%d", page), "catalog")
			if d.Items == nil || d.Paging.Total == nil || *d.Paging.Total != n || d.Paging.Page != page || len(d.Items) != min(10, n-seen) {
				t.Fatalf("%d статей, страница %d: %+v", n, page, d.Paging)
			}
			for _, a := range d.Items {
				if a.ID != string(rows[seen].ID) {
					t.Fatalf("%d: неверный порядок при одинаковой дате", seen)
				}
				seen++
			}
			if !d.Paging.HasNext {
				break
			}
		}
		if seen != n {
			t.Fatalf("получено %d из %d", seen, n)
		}
	}
	rows[0].Subscriptions = r.snapshot.Subscriptions
	rows[0].Unavailable, rows[0].Manual = true, true
	rows[1].Status, rows[1].MDID = "html", 0
	rows[2].Status = "check"
	rows[3].Status, rows[3].MDID, rows[3].HTMLID = "waiting", 0, 0
	rows[4].Status, rows[4].MDID, rows[4].HTMLID = "waiting", 0, 0
	rows[4].Active = "queued"
	rows[5].Status, rows[5].MDID, rows[5].HTMLID = "waiting", 0, 0
	rows[5].MissingCopy, rows[5].Unavailable, rows[5].HasError = true, true, true
	rows[12].Author = "Только на второй странице"
	d := get(s, "catalog?size=10", "catalog")
	if len(d.Items) != 10 || d.Paging.Total == nil || *d.Paging.Total != 12 || !d.Paging.HasNext || !slices.Equal(d.Sizes, []int{10, 25, 50, 100, 500}) {
		t.Fatal("неверная страница", d.Paging, d.Sizes)
	}
	a := d.Items[0]
	if a.Seq != "9007199254740993" || a.Title != "Статья №9007199254740993" || a.Original != "" || len(a.Subscriptions) != 1 || a.Subscriptions[0].ID != a.Seq || a.Published == nil || *a.Published != "2010-03-01" || a.Topics == nil || a.Types == nil {
		t.Fatal("метаданные", a)
	}
	if !d.Items[1].Readable || d.Items[2].Readable || !d.Items[3].CanProcess || d.Items[4].CanProcess {
		t.Fatal("неверные действия над статьями")
	}
	if !slices.ContainsFunc(d.Fields, func(f catalogField) bool {
		return f.Key == "author" && len(f.Options) == 1 && f.Options[0].Value == rows[12].Author
	}) {
		t.Fatal("справочник ограничен текущей страницей")
	}
	if d = get(s, "catalog?size=10&page=99", "catalog"); d.Paging.Page != 2 || len(d.Items) != 2 || d.Canonical != "/catalog?page=2&size=10" {
		t.Fatal("не выбрана последняя страница", d.Paging, d.Canonical)
	}
	for _, size := range []int{25, 50, 100, 500} {
		if d = get(s, fmt.Sprintf("catalog?size=%d", size), "catalog"); d.Paging.Size != size || len(d.Items) != 12 {
			t.Fatal("размер страницы", size, d.Paging)
		}
	}
	for _, server := range []http.Handler{s, preview} {
		if d = get(server, "catalog?missing=1", "catalog"); d.Missing == nil || *d.Missing != 1 || !slices.Contains(d.Flags, "missing") || len(d.Items) != 1 || d.Items[0].CanProcess {
			t.Fatal("недоступны без копии", d)
		}
	}
	if d = get(preview, "catalog?unavailable=1&manual_html=1&subscription_id=9007199254740993", "catalog"); len(d.Items) != 1 || !d.Items[0].Readable {
		t.Fatal("совместные фильтры", d)
	}
	if d = get(preview, "catalog?status=waiting", "catalog"); len(d.Items) != 2 || d.Items[0].CanProcess {
		t.Fatal("доступ только для чтения", d)
	}
	if d = get(preview, "dashboard", "dashboard"); len(d.Recent) != 3 || len(d.Older) != 3 || d.Suggestion == nil || d.Counts["total"] != 12 {
		t.Fatal("обзор", d)
	}
	if len(d.Groups) != 2 || d.Groups["topic"] == nil || d.Groups["year"] == nil {
		t.Fatalf("на обзоре нужны только тематики и годы: %v", d.Groups)
	}
	first := string(rows[8].ID)
	d = get(preview, "collection?first="+first, "collection")
	if len(d.Items) != 5 || d.Items[0].ID != first || !strings.HasPrefix(d.Canonical, "/collection?collection="+first+",") {
		t.Fatal("выбор подборки", d)
	}
	fixed := get(preview, strings.TrimPrefix(d.Canonical, "/"), "collection")
	seen := map[string]bool{}
	for i, a := range fixed.Items {
		if a.ID != d.Items[i].ID || seen[a.ID] || a.ID == string(rows[0].ID) || !a.Readable {
			t.Fatal("повтор подборки", fixed)
		}
		seen[a.ID] = true
	}
	if len(seen) != 5 {
		t.Fatal("неполный повтор подборки")
	}
	rows[8].Status = "check"
	if d = get(preview, "collection?collection="+first+","+string(rows[7].ID), "collection"); len(d.Items) != 1 || d.Items[0].ID != string(rows[7].ID) {
		t.Fatal("проверить пригодность без подмены выбора", d)
	}
}

func TestUICatalogLongPage(t *testing.T) {
	s, r := catalogServer(t)
	r.snapshot.Articles = catalogRows(t, 5000)
	const path = "/catalog?size=25&page=200"
	start := time.Now()
	w := coreResponse(t, s, coreRequest("GET", uiPrefix+path, nil), 200)
	t.Logf("5000 статей, API: %d байт за %s", w.Body.Len(), time.Since(start))
	var p struct {
		Data struct {
			Items  []uiCatalogItem
			Paging uiPage
		}
	}
	if json.Unmarshal(w.Body.Bytes(), &p) != nil || len(p.Data.Items) != 25 || p.Data.Paging.Total == nil || *p.Data.Paging.Total != 5000 || p.Data.Paging.HasNext || w.Body.Len() > 100000 {
		t.Fatal("неверный состав страницы")
	}
	if apiOnly {
		return
	}
	start = time.Now()
	old := coreResponse(t, s, coreRequest("GET", path, nil), 200)
	t.Logf("5000 статей, HTML: %d байт за %s", old.Body.Len(), time.Since(start))
	rest := old.Body.String()
	for _, item := range p.Data.Items {
		var ok bool
		_, rest, ok = strings.Cut(rest, `id="article-`+item.ID+`"`)
		if !ok {
			t.Fatalf("порядок не совпадает с HTML: %s", item.ID)
		}
	}
}

func TestUICatalogAddAndProcess(t *testing.T) {
	s, r := catalogServer(t)
	call := articleSession(t, s)
	post := func(path, body string, status int) string {
		t.Helper()
		return call(coreRequest("POST", "/api/ui/v1"+path, strings.NewReader(body)), status).Body.String()
	}
	if bad := post("/articles", "url=https://private.invalid/", 422); !strings.Contains(bad, "invalid_article_url") || strings.Contains(bad, "private.invalid") {
		t.Fatal("небезопасный ответ на ошибку ввода", bad)
	}
	a := source.Address{Adapter: "business.habr.com", ExternalKey: "620", URL: habrBusinessURL}
	r.expect([]source.Address{a}, true)
	var saved struct{ Target string }
	if err := json.Unmarshal([]byte(post("/articles", "url="+a.URL, 200)), &saved); err != nil {
		t.Fatal(err)
	}
	if r.want != nil || saved.Target != "/articles/"+string(a.ArticleID()) {
		t.Fatal("статья не добавлена или неверная ссылка на карточку", saved.Target)
	}
	r.expect([]source.Address{a}, false)
	repeat := coreResponse(t, s, articleRequest("text/uri-list", habrBusinessURL+"?from=feed"), 200)
	var report articleReport
	if err := json.Unmarshal(repeat.Body.Bytes(), &report); err != nil || len(report.Results) != 1 || report.Results[0] != (articleResult{1, "existing", a.ArticleID()}) {
		t.Fatal("повтор через локальный API", repeat.Body.String())
	}
	r.snapshot.Articles = []store.LibraryRow{{ID: a.ArticleID(), Seq: 1, Adapter: a.Adapter, URL: a.URL, Status: "waiting"}}
	check := func(canProcess bool) {
		t.Helper()
		w := call(coreRequest("GET", "/api/ui/v1/catalog", nil), 200)
		var d struct {
			Data struct{ Items []uiCatalogItem }
		}
		if err := json.Unmarshal(w.Body.Bytes(), &d); err != nil || len(d.Data.Items) != 1 || d.Data.Items[0].ID != string(a.ArticleID()) || d.Data.Items[0].CanProcess != canProcess || d.Data.Items[0].Readable {
			t.Fatalf("действия после добавления или обработки: %s (%v)", w.Body.String(), err)
		}
	}
	check(true)
	r.process = a.ArticleID()
	post(saved.Target+"/jobs", "mode=process&snapshot_id=0", 200)
	if r.process != "" {
		t.Fatal("обработка не запрошена")
	}
	r.snapshot.Articles[0].Active = "queued"
	check(false)
}
