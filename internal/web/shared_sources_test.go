package web

import (
	"context"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/jtprogru/afterlink/internal/httpclient"
	"github.com/jtprogru/afterlink/internal/store"
)

type sectionSpy struct {
	sectionStore
	created  []store.SourceInput
	interval int
}

func (s *sectionSpy) RegisterSource(_ context.Context, in store.SourceInput) (int64, error) {
	s.created = append(s.created, in)
	return 1, nil
}

func (s *sectionSpy) AttachFeed(_ context.Context, id, revision int64, raw string, interval int) error {
	if id != 1 || revision != 2 || raw != "https://old.example/private-marker" || interval != 30 {
		return store.ErrInvalid
	}
	return nil
}

func (s *sectionSpy) SourceRules(context.Context) ([]store.SourceRule, error) {
	return []store.SourceRule{{ID: 1, Revision: 2, SourceInput: store.SourceInput{Name: "Раздел", Question: "team", Host: "example.org", PathPrefix: "/team/"}, Subscriptions: []store.Subscription{
		{ID: 3, FeedID: 7, Revision: 2, State: "active", URL: "https://rss.example/private-marker"},
		{ID: 5, FeedID: 9, Revision: 1, State: "paused", Blocked: "HTTP 403", URL: "https://blocked.example/private-marker"},
		{ID: 4, FeedID: 8, State: "retired", URL: "https://old.example/private-marker"},
	}}}, nil
}

func (s *sectionSpy) FeedRateLimits(context.Context, int64) (map[string]int64, error) {
	return nil, nil
}

func (s *sectionSpy) SetFeedInterval(_ context.Context, id, revision int64, minutes int) error {
	if id != 7 || revision != 2 {
		return store.ErrConflict
	}
	s.interval = minutes
	return nil
}

func mockSourcesServer(t *testing.T, direct DirectFeeds, sections sectionStore) *Server {
	t.Helper()
	s, err := newServer(&catalogReader{}, coreHost)
	if err != nil {
		t.Fatal(err)
	}
	s.intake, s.direct, s.sections = &intakeSpy{t: t}, direct, sections
	if _, err := s.routes(); err != nil {
		t.Fatal(err)
	}
	return s
}

func sharedSourcesServer(t *testing.T) (*Server, *directFeedSpy, *sectionSpy) {
	t.Helper()
	direct := &directFeedSpy{inserted: true, rows: []store.DirectFeed{{ID: 7, SubscriptionID: 27, Revision: 3, Name: "Прямая", State: "paused"}}}
	sections := &sectionSpy{}
	return mockSourcesServer(t, direct, sections), direct, sections
}

func TestUISharedSources(t *testing.T) {
	s, direct, sections := sharedSourcesServer(t)
	api := feedAPI(t, s)
	if b := api("/bootstrap", "", 200); !strings.Contains(b, `"sources":true`) || !strings.Contains(b, `"directFeeds":true`) {
		t.Fatal(b)
	}
	for _, path := range []string{"/sources", "/sources?kind=direct"} {
		if b := api(path, "", 200); !strings.Contains(b, `"screen":"direct_feeds"`) || !strings.Contains(b, `"SubscriptionID":"27"`) || !strings.Contains(b, "Прямая") || strings.Contains(b, "Раздел") {
			t.Fatal(b)
		}
	}
	if b := api("/sources?kind=section&state=paused", "", 200); !strings.Contains(b, `"screen":"sources"`) || !strings.Contains(b, "blocked.example") || strings.Contains(b, "old.example") {
		t.Fatal(b)
	}
	if b := api("/sources?kind=section&state=retired", "", 200); !strings.Contains(b, "old.example") || strings.Contains(b, "rss.example") {
		t.Fatal(b)
	}
	for _, kind := range []string{"", "other", "direct&kind=section"} {
		api("/sources?kind="+kind, "", 422)
	}
	feed := "feed_url=https://rss.example/private-marker"
	for _, body := range []string{feed, "kind=&" + feed, "kind=other&" + feed, "kind=direct&kind=section&" + feed, "kind=section&" + feed} {
		api("/sources", body, 422)
	}
	if direct.action != "" || len(sections.created) != 0 {
		t.Fatal("запись при неоднозначной или ошибочной форме")
	}
	form := url.Values{"kind": {"section"}, "name": {" Раздел "}, "home_url": {"https://example.org/"}, "host": {"EXAMPLE.org"}, "path_prefix": {"/team/"}}
	if b := api("/sources", form.Encode(), 200); !strings.Contains(b, `"target":"/sources?kind=section"`) || direct.action != "" || len(sections.created) != 1 || sections.created[0].Host != "example.org" || sections.created[0].Name != "Раздел" {
		t.Fatal("создание источника без ленты", b, sections.created)
	}
	api("/sources", "kind=direct&"+feed, 200)
	if direct.action != "add" || direct.raw != "https://rss.example/private-marker" || len(sections.created) != 1 {
		t.Fatal("запись не в ту подписку")
	}
	api("/sources/feeds/7/interval", "revision=2&interval_minutes=60", 200)
	if sections.interval != 60 || direct.action != "add" {
		t.Fatal("действие раздела затронуло прямую подписку")
	}
	if b := api("/sources/1/subscriptions", "revision=2&feed_url=https://old.example/private-marker", 200); !strings.Contains(b, `"target":"/sources?kind=section"`) {
		t.Fatal("повторное подключение возвращает к источникам", b)
	}
}

func TestUISharedFirstPoll(t *testing.T) {
	s, direct, _ := sharedSourcesServer(t)
	s.client = &httpclient.Client{Policy: httpclient.DefaultPolicy(), Transport: &sourceTransport{}}
	api := feedAPI(t, s)
	const form = "kind=direct&start=1&feed_url=https://rss.example/private-marker"
	direct.rows[0].State = "priming"
	direct.rows = append([]store.DirectFeed{{ID: 1, SubscriptionID: 7, State: "priming", Revision: 1}}, direct.rows...)
	if b := api("/sources", form, 200); direct.action != "poll" || direct.id != 7 || direct.revision != 3 || !strings.Contains(b, "отложено до") {
		t.Errorf("первая проверка общей ленты: id=%d, revision=%d, ответ: %s", direct.id, direct.revision, b)
	}
	direct.rows[1].State = "paused"
	if b := api("/sources", form, 200); direct.action != "add" || !strings.Contains(b, "добавлена") || !strings.Contains(b, "не подтверждён") {
		t.Error("после паузы нельзя опрашивать ленту или повторять добавление", b)
	}
	direct.rows[1].State = "priming"
	direct.listErr = store.ErrDatabase
	if b := api("/sources", form, 200); direct.action != "add" || !strings.Contains(b, "не подтверждён") {
		t.Error("ошибка чтения ревизии не отменяет добавление и не разрешает опрос", b)
	}
}

func TestSingleSourceKind(t *testing.T) {
	for _, tc := range []struct {
		kind, other string
		direct      DirectFeeds
		sections    sectionStore
	}{
		{"direct", "section", &directFeedSpy{}, nil},
		{"section", "direct", nil, &sectionSpy{}},
	} {
		s := mockSourcesServer(t, tc.direct, tc.sections)
		api := feedAPI(t, s)
		api("/sources?kind="+tc.other, "", 422)
		if !apiOnly {
			body := coreResponse(t, s, coreRequest("GET", "/sources", nil), 200).Body.String()
			if strings.Contains(body, "Виды подписок") || !strings.Contains(body, `href="/sources?state=retired"`) || !strings.Contains(body, `name="kind" value="`+tc.kind+`"`) {
				t.Errorf("%s: при одном виде нужен прежний список без переключателя", tc.kind)
			}
		}
	}
}

func TestUISharedSourcesPage(t *testing.T) {
	if apiOnly {
		t.Skip("без встроенного интерфейса")
	}
	s, direct, sections := sharedSourcesServer(t)
	check := func(path string, want ...string) {
		t.Helper()
		body := coreResponse(t, s, coreRequest("GET", path, nil), 200).Body.String()
		if strings.Contains(body, "private-marker") {
			t.Fatal("показан адрес ленты", path)
		}
		fields := 2 // Создание и отбор. В архиве — только отбор.
		if strings.Contains(path, "state=retired") {
			fields = 1
		}
		if strings.Count(body, `name="kind"`) != fields {
			t.Errorf("%s: неверное число полей kind", path)
		}
		for _, text := range want {
			if !strings.Contains(body, text) {
				t.Errorf("%s: нет %q", path, text)
			}
		}
	}
	check("/sources", `href="/sources?kind=direct" aria-current="page"`, "Прямые подписки", `href="/sources?kind=section"`,
		`name="kind" value="direct"`, `action="/feeds/7/enable"`, `/inbox?subscription_id=27&amp;state=all`, `href="/sources?kind=direct&amp;state=retired"`)
	check("/sources?kind=section&q=team", `href="/sources?kind=section" aria-current="page"`, "Все источники", `aria-label="Отбор источников"`,
		`name="kind" value="section"`, `action="/sources/feeds/7/poll"`, `action="/sources/feeds/7/interval"`, `action="/sources/feeds/9/unblock"`,
		`action="/subscriptions/3/pause"`, `/inbox?subscription_id=3&amp;state=all`, `name="return" value="/sources?kind=section&amp;q=team"`)
	check("/sources?kind=section&q=other", "Источников не найдено", `class="btn" href="/sources?kind=section"`)
	check("/sources?kind=section&state=retired&q=team", `href="/sources?kind=section&amp;state=retired" aria-current="page"`,
		`class="btn" href="/sources?kind=section&amp;state=retired"`, `name="kind" value="section"`, `name="state" value="retired"`, "отсоединённые", `/inbox?subscription_id=4&amp;state=all`)

	cookie, csrf, _ := coreSession(t, s)
	post := func(path string, form url.Values, status int) *httptest.ResponseRecorder {
		t.Helper()
		form.Set("csrf", csrf)
		r := coreRequest("POST", path, strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.AddCookie(cookie)
		return coreResponse(t, s, r, status)
	}
	const filtered = "/sources?kind=section&q=team"
	interval := url.Values{"return": {filtered}, "revision": {"2"}, "interval_minutes": {"45"}}
	if w := post("/sources/feeds/7/interval", interval, 303); w.Header().Get("Location") != filtered || sections.interval != 45 || direct.action != "" {
		t.Error("изменение интервала не вернуло к отбору разделов")
	}
	attach := url.Values{"return": {filtered + "&state=retired"}, "revision": {"2"}, "feed_url": {"https://old.example/private-marker"}}
	if w := post("/sources/1/subscriptions", attach, 303); w.Header().Get("Location") != "/sources?kind=section" {
		t.Error("повторное подключение не вернуло к текущим источникам")
	}
	form := url.Values{"kind": {"section"}, "name": {"Раздел"}, "home_url": {"https://example.org/"}, "host": {"example.org"}, "path_prefix": {"/team/"},
		"feed_url": {"https://rss.example/private-marker"}, "interval_minutes": {"1"}, "return": {filtered}}
	body := post("/sources", form, 422).Body.String()
	if !strings.Contains(body, `name="kind" value="section"`) || !strings.Contains(body, `href="/sources?kind=section&amp;q=team"`) || strings.Contains(body, "private-marker") {
		t.Error("неверный возврат из формы с ошибкой")
	}
	form.Del("interval_minutes")
	for _, target := range []string{"/sources?kind=direct", "/sources?kind=section&kind=direct", "//outside.example/sources?kind=section"} {
		form.Set("return", target)
		post("/sources", form, 422)
	}
	if len(sections.created) != 0 {
		t.Fatal("запись до проверки адреса возврата")
	}
}
