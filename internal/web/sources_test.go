package web

import (
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

type sourceTransport struct{ calls int }

func (tr *sourceTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	tr.calls++
	items := ""
	if tr.calls > 1 {
		items = `<item><title>&lt;b&gt;Я&lt;/b&gt;</title><link>https://habr.com/ru/articles/42/</link></item>
		<item><title>Статья для API</title><link>https://habr.com/ru/articles/43/</link></item>`
	}
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/rss+xml"}}, Body: io.NopCloser(strings.NewReader(`<rss version="2.0"><channel>` + items + `</channel></rss>`))}, nil
}

func TestSourcesNoNetwork(t *testing.T) {
	s, db := coreServer(t)
	cookie, csrf, _ := coreSession(t, s)
	tr := &sourceTransport{}
	s.client.Transport = tr
	now := time.Now()
	s.client.Now = func() time.Time { return now }
	s.now = s.client.Now
	post := func(path string, data url.Values, status int) string {
		t.Helper()
		data.Set("csrf", csrf)
		r := coreRequest("POST", path, strings.NewReader(data.Encode()))
		r.AddCookie(cookie)
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		return coreResponse(t, s, r, status).Body.String()
	}
	form := url.Values{"name": {"Пример"}, "home_url": {"https://habr.com/"}, "host": {"habr.com"}, "path_prefix": {"/ru/"}, "feed_url": {"https://feed.example/path-marker/rss?lang=query-marker"}, "interval_minutes": {"4"}}
	if body := post("/sources", form, 422); !strings.Contains(body, "Пример") || strings.Contains(body, "marker") || !strings.Contains(body, "заново") {
		t.Fatal("неверное восстановление формы")
	}
	form.Set("interval_minutes", "30")
	post("/sources", form, 303)
	get := func(path string) string { return coreResponse(t, s, coreRequest("GET", path, nil), 200).Body.String() }
	if body := get("/sources"); !strings.Contains(body, "feed.example") || strings.Contains(body, "marker") {
		t.Fatal("list or privacy")
	}
	post("/subscriptions/1/enable", url.Values{"revision": {"1"}}, 303)
	post("/subscriptions/1/pause", url.Values{"revision": {"1"}}, 409)
	post("/subscriptions/1/pause", url.Values{"revision": {"2"}}, 303)
	post("/subscriptions/1/enable", url.Values{"revision": {"3"}}, 303)
	post("/feeds/1/poll", url.Values{"revision": {"4"}, "feed_url": {"https://other.example/"}, "confirm": {"1"}}, 422)
	if tr.calls != 0 || !strings.Contains(get("/sources"), "Ожидает первой проверки") {
		t.Fatal("implicit network")
	}
	if _, err := db.Writer.Exec(`insert into http_limits values('habr.com',?,'rate_limit')`, now.UnixMilli()+5000); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(get("/sources"), "HTTP 429") {
		t.Fatal("missing shared limit")
	}
	now = now.Add(6 * time.Second)
	if strings.Contains(get("/sources"), "HTTP 429") {
		t.Fatal("expired shared limit")
	}
	for _, revision := range []string{"4", "5"} {
		post("/feeds/1/poll", url.Values{"revision": {revision}, "confirm": {"1"}}, 303)
		now = now.Add(time.Minute)
	}
	if tr.calls != 2 {
		t.Fatal("missing poll")
	}
	if body := get("/inbox?q=я&subscription_id=1"); !strings.Contains(body, "&lt;b&gt;Я") || !strings.Contains(body, "В библиотеку") {
		t.Fatal("missing row")
	}
	var n int
	if err := db.DB.QueryRow(`select (select count(*) from articles)+(select count(*) from jobs)`).Scan(&n); err != nil || n != 0 {
		t.Fatal(n, err)
	}
	post("/inbox/1/skip", url.Values{"decision": {"new"}}, 303)
	post("/inbox/1/save", url.Values{"decision": {"new"}}, 409)
	post("/inbox/1/restore", url.Values{"decision": {"skipped"}}, 303)
	post("/inbox/1/save", url.Values{"decision": {"new"}}, 303)
	post("/inbox/2/skip", url.Values{"decision": {"new"}}, 303)
	coreResponse(t, s, articleRequest("text/uri-list", "https://habr.com/en/articles/43/"), 200)
	if err := db.DB.QueryRow(`SELECT count(*) FROM discoveries WHERE discovery_id=2 AND decision='skipped' AND article_id IS NOT NULL`).Scan(&n); err != nil || n != 1 {
		t.Fatal("решение потеряно при добавлении через API", err)
	}
	for _, state := range []string{"new", "skipped", "saved"} {
		body := get("/inbox?state=" + state)
		if strings.Contains(body, "Статья для API") != (state == "saved") || state == "saved" && strings.Count(body, "Карточка") != 2 {
			t.Fatal("неверный список после добавления через API", state)
		}
	}
}
