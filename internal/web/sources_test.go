package web

import (
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jtprogru/afterlink/internal/feeds"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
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
	s, m := sectionServer(t)
	cookie, csrf, _ := coreSession(t, s)
	tr := s.client.Transport.(*sourceTransport)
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
	in := store.SourceInput{Name: "Пример", HomeURL: "https://habr.com/", Host: "habr.com", PathPrefix: "/ru/", FeedURL: form.Get("feed_url"), IntervalMinutes: 30}
	if len(m.created) != 1 || m.created[0] != in {
		t.Fatal("создание источника", m.created)
	}
	m.rule = store.SourceRule{ID: 1, Revision: 1, SourceInput: in, Subscriptions: []store.Subscription{{ID: 1, FeedID: 1, Revision: 1, State: "paused", URL: in.FeedURL}}}
	get := func(path string) string { return coreResponse(t, s, coreRequest("GET", path, nil), 200).Body.String() }
	if body := get("/sources"); !strings.Contains(body, "feed.example") || strings.Contains(body, "marker") {
		t.Fatal("list or privacy")
	}
	m.changes = []subscriptionChange{{1, "enable", nil}, {1, "pause", store.ErrConflict}, {2, "pause", nil}, {3, "enable", nil}}
	post("/subscriptions/1/enable", url.Values{"revision": {"1"}}, 303)
	post("/subscriptions/1/pause", url.Values{"revision": {"1"}}, 409)
	post("/subscriptions/1/pause", url.Values{"revision": {"2"}}, 303)
	post("/subscriptions/1/enable", url.Values{"revision": {"3"}}, 303)
	post("/feeds/1/poll", url.Values{"revision": {"4"}, "feed_url": {"https://other.example/"}, "confirm": {"1"}}, 422)
	m.rule.Subscriptions[0].State = "priming"
	if tr.calls != 0 || !strings.Contains(get("/sources"), "Ожидает первой проверки") {
		t.Fatal("implicit network")
	}
	m.limits = map[string]int64{"habr.com": m.now.Add(5 * time.Second).UnixMilli()}
	if !strings.Contains(get("/sources"), "HTTP 429") {
		t.Fatal("missing shared limit")
	}
	m.now = m.now.Add(6 * time.Second)
	m.limits = nil
	if strings.Contains(get("/sources"), "HTTP 429") {
		t.Fatal("expired shared limit")
	}
	m.lease = store.FeedLease{ID: 1, Host: "feed.example", URL: in.FeedURL, URLDigest: feeds.Digest(in.FeedURL), Token: "lease"}
	for i, revision := range []string{"4", "5"} {
		m.lease.Revision = int64(4 + i)
		m.lease.Scopes = []store.FeedScope{{ID: 1, Host: in.Host, PathPrefix: in.PathPrefix, Priming: i == 0}}
		post("/feeds/1/poll", url.Values{"revision": {revision}, "confirm": {"1"}}, 303)
		m.now = m.now.Add(time.Minute)
	}
	if tr.calls != 2 || len(m.issues) != 2 || len(m.issues[0].Candidates) != 0 || len(m.issues[1].Candidates) != 2 {
		t.Fatal("неверный результат опросов", tr.calls, m.issues)
	}
	candidates := m.issues[1].Candidates
	first := store.Discovery{ID: 1, URL: candidates[0].URL, Title: candidates[0].Meta.Title, Decision: "new", Supported: true}
	m.page.Items = []store.Discovery{first}
	if body := get("/inbox?q=я&subscription_id=1"); !strings.Contains(body, "&lt;b&gt;Я") || !strings.Contains(body, "В библиотеку") || m.filter.Query != "я" || m.filter.SubscriptionID != 1 {
		t.Fatal("неверное отображение или отбор находки", m.filter)
	}
	m.decisions = []discoveryDecision{{1, "new", "skip", nil}, {1, "new", "save", store.ErrConflict}, {1, "skipped", "restore", nil}, {1, "new", "save", nil}, {2, "new", "skip", nil}}
	post("/inbox/1/skip", url.Values{"decision": {"new"}}, 303)
	post("/inbox/1/save", url.Values{"decision": {"new"}}, 409)
	post("/inbox/1/restore", url.Values{"decision": {"skipped"}}, 303)
	post("/inbox/1/save", url.Values{"decision": {"new"}}, 303)
	post("/inbox/2/skip", url.Values{"decision": {"new"}}, 303)
	alias, err := source.Resolve("https://habr.com/en/articles/43/")
	if err != nil || alias.ArticleID() != candidates[1].Address.ArticleID() {
		t.Fatal("у находки и адреса API разные ключи", err)
	}
	m.expect([]source.Address{alias}, true)
	coreResponse(t, s, articleRequest("text/uri-list", alias.URL), 200)
	first.ArticleID = candidates[0].Address.ArticleID()
	second := store.Discovery{ID: 2, URL: candidates[1].URL, Title: candidates[1].Meta.Title, Decision: "skipped", ArticleID: alias.ArticleID()}
	m.page.Items = nil
	for _, state := range []string{"new", "skipped", "saved"} {
		if state == "saved" {
			m.page.Items = []store.Discovery{first, second}
		}
		body := get("/inbox?state=" + state)
		if m.filter.State != state || strings.Contains(body, "Статья для API") != (state == "saved") || state == "saved" && (strings.Count(body, "Карточка") != 2 || strings.Contains(body, "/inbox/2/restore")) {
			t.Fatal("неверный список после добавления через API", state)
		}
	}
}
