package web

import (
	"context"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jtprogru/afterlink/internal/feeds"
	"github.com/jtprogru/afterlink/internal/httpclient"
	"github.com/jtprogru/afterlink/internal/store"
)

type directFeedSpy struct {
	feeds.FeedStore
	rows              []store.DirectFeed
	action, name, raw string
	id, revision, now int64
	interval          int
	inserted          bool
	err, listErr      error
}

func (d *directFeedSpy) Feeds(context.Context) ([]store.DirectFeed, error) {
	return d.rows, d.listErr
}

func (d *directFeedSpy) CreateFeed(_ context.Context, name, raw string, interval int, enabledAt *int64) (int64, bool, error) {
	d.action, d.name, d.raw, d.interval = "add", name, raw, interval
	if enabledAt != nil {
		d.now = *enabledAt
	}
	return 7, d.inserted, d.err
}

func (d *directFeedSpy) EditFeed(_ context.Context, id, revision int64, name string, interval int) error {
	d.action, d.id, d.revision, d.name, d.interval = "edit", id, revision, name, interval
	return d.err
}

func (d *directFeedSpy) ReplaceFeed(_ context.Context, id, revision int64, raw string) (int64, error) {
	d.action, d.id, d.revision, d.raw = "replace", id, revision, raw
	return 10, d.err
}

func (d *directFeedSpy) RestoreFeed(_ context.Context, id, revision int64, raw string) error {
	d.action, d.id, d.revision, d.raw = "restore", id, revision, raw
	return d.err
}

func (d *directFeedSpy) ControlFeed(_ context.Context, id, revision int64, action string, now int64) error {
	d.action, d.id, d.revision, d.now = action, id, revision, now
	return d.err
}

func (d *directFeedSpy) ClaimFeed(_ context.Context, id, revision int64, clock func() time.Time, _ time.Duration, _ int) (store.FeedLease, error) {
	d.action, d.id, d.revision = "poll", id, revision
	return store.FeedLease{Until: clock().Add(time.Minute).UnixMilli()}, d.err
}

func directFeedServer(t *testing.T, d *directFeedSpy) *Server {
	t.Helper()
	s, err := newServer(&catalogReader{}, coreHost)
	if err != nil {
		t.Fatal(err)
	}
	s.intake, s.direct = &intakeSpy{t: t}, d
	s.client = &httpclient.Client{Policy: httpclient.DefaultPolicy(), Transport: &sourceTransport{}}
	s.now = func() time.Time { return time.UnixMilli(120000) }
	s.client.Now = s.now
	s.mux.HandleFunc("GET /{$}", s.dashboard)
	s.sourcesRoutes(s.mux)
	return s
}

func TestDirectFeedsPage(t *testing.T) {
	d := &directFeedSpy{rows: []store.DirectFeed{
		{ID: 7, SubscriptionID: 27, Revision: 3, Name: "Мир <RSS>", Host: "news.example", State: "active", Format: "RSS", IntervalMinutes: 45,
			LastAttemptAt: 110000, LastSuccessAt: 80000, NextPollAt: 150000, BaselineAt: 70000, Summary: "Записей: 0", LimitedUntil: 180000},
		{ID: 8, SubscriptionID: 28, Revision: 4, Name: "Мир <RSS>", State: "paused", LimitedUntil: 120000},
		{ID: 9, SubscriptionID: 29, Revision: 5, Host: "atom.example", State: "priming", Error: "HTTP 403", ErrorCount: 2, BlockedReason: "HTTP 403", RetryAt: 240000},
		{ID: 10, SubscriptionID: 30, Revision: 6, Name: "История", State: "retired", BlockedReason: "HTTP 401"},
		{ID: 11, SubscriptionID: 31, Revision: 2, State: "priming", Error: "HTTP 406", URLMask: true},
	}}
	s := directFeedServer(t, d)
	get := func(path string) string { return coreResponse(t, s, coreRequest("GET", path, nil), 200).Body.String() }
	body := get("/sources")
	for _, want := range []string{
		"Подписки", "Мир &lt;RSS&gt; · №7", "Мир &lt;RSS&gt; · №8", "atom.example · №9", "Записей: 0", "HTTP 403", "HTTP 429",
		"00:01:50 UTC", "00:01:20 UTC", "00:02:30 UTC", "00:01:10 UTC", "00:04:00 UTC",
		"/feeds/7/poll", "/feeds/7/import", "Добавить и проверить", "Добавить на паузе", "/feeds/7/pause", "/feeds/8/enable", "/feeds/9/unblock", `href="/sources?state=retired"`, "/feeds/7/replace", "/feeds/11/replace", "Вместо ленты указан адрес раздела", "HTTP 406",
		"/inbox?subscription_id=27&amp;state=all", `name="confirm" value="1" required`, `name="revision" value="3"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("нет %q", want)
		}
	}
	for _, hidden := range []string{"home_url", "path_prefix", "/feeds/8/poll", "/feeds/8/import", "/feeds/9/import", "История · №10", "/feeds/10/", "/feeds/9/poll", "/feeds/11/poll", "/feeds/11/enable", "data-live"} {
		if strings.Contains(body, hidden) {
			t.Errorf("лишнее поле или действие: %s", hidden)
		}
	}
	body = get("/sources?state=retired&q=история")
	for _, want := range []string{"Архив подписок", "История · №10", "В архиве", "/feeds/10/restore", "/feeds/10/edit", "/inbox?subscription_id=30&amp;state=all", `name="state" value="retired"`} {
		if !strings.Contains(body, want) {
			t.Errorf("в архиве нет %q", want)
		}
	}
	for _, hidden := range []string{"Блокировка", "/feeds/10/import", "/feeds/10/replace", "/feeds/10/enable", "/feeds/10/retire", "Новая подписка"} {
		if strings.Contains(body, hidden) {
			t.Errorf("лишнее в архиве: %s", hidden)
		}
	}
	if strings.Contains(get("/sources?q=история"), "<article ") || !strings.Contains(get("/sources?state=retired&q=мир"), "В архиве ничего не найдено") {
		t.Fatal("поиск должен оставаться в выбранном разделе")
	}
	body = get("/sources?q=мИр&state=paused")
	if strings.Count(body, "<article ") != 1 || !strings.Contains(body, "/feeds/8/enable") || strings.Contains(body, "HTTP 429") {
		t.Fatal("отбор по имени и состоянию или истечение ограничения")
	}
	coreResponse(t, s, coreRequest("GET", "/sources?state=new", nil), 422)
	coreResponse(t, s, coreRequest("GET", "/feeds/7/poll", nil), 405)
	if d.action != "" {
		t.Fatal("действие при просмотре", d.action)
	}
}

func TestDirectFeedForms(t *testing.T) {
	d := &directFeedSpy{inserted: true}
	s := directFeedServer(t, d)
	cookie, csrf, _ := coreSession(t, s)
	const raw = "https://news.example/private-marker?token=query-marker"
	post := func(path, fields string, status int) string {
		t.Helper()
		r := coreRequest("POST", path, strings.NewReader("csrf="+csrf+"&"+fields))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.AddCookie(cookie)
		w := coreResponse(t, s, r, status)
		body := w.Body.String()
		if status == 303 {
			target := w.Header().Get("Location")
			if !validTarget(target, false) || !strings.HasPrefix(target, "/sources") || strings.Contains(target, "marker") {
				t.Fatal("неверный возврат")
			}
			get := coreRequest("GET", target, nil)
			get.AddCookie(cookie)
			for _, c := range w.Result().Cookies() {
				get.AddCookie(c)
			}
			body = coreResponse(t, s, get, 200).Body.String()
		}
		if strings.Contains(body, "marker") {
			t.Fatal("адрес ленты отражён в ответе")
		}
		return body
	}
	for _, tc := range [][2]string{
		{"/sources", "feed_url=a&feed_url=b"}, {"/sources", "feed_url=a&interval_minutes=0"},
		{"/sources", "name=Лента"}, {"/sources", "start=2&feed_url=a"}, {"/feeds/7/import", "revision=3"}, {"/feeds/7/restore", "revision=3"},
		{"/feeds/7/replace", "revision=3&feed_url=a"}, {"/feeds/7/replace", "revision=3&confirm=1&feed_url=a&feed_url=b"},
		{"/feeds/7/replace", "revision=3&confirm=1&feed_url=https://news.example/blog/*"},
		{"/feeds/7/poll", "revision=3"}, {"/feeds/7/unblock", "revision=3&confirm=0"},
		{"/feeds/7/poll", "revision=0&confirm=1"}, {"/feeds/7/poll", "revision=3&confirm=1&feed_url=a"},
		{"/feeds/7/pause", "revision=3&return=/catalog"}, {"/feeds/7/retire", "revision=3&revision=4"},
		{"/feeds/0/edit", "revision=3&interval_minutes=30"}, {"/feeds/7/edit", "revision=3&interval_minutes=1441"},
	} {
		post(tc[0], tc[1], 422)
	}
	post("/sources", "csrf=other", 403)
	post("/sources/7/subscriptions", "revision=3", 404)
	if d.action != "" {
		t.Fatal("действие при отклонённом запросе", d.action)
	}
	form := "name=Пример&feed_url=" + url.QueryEscape(raw)
	d.err = store.ErrInvalid
	body := post("/sources", form+"&interval_minutes=42", 422)
	if !strings.Contains(body, "Пример") || !strings.Contains(body, `value="42"`) || !strings.Contains(body, "заново") {
		t.Fatal("потеряны настройки формы или подсказка о повторном вводе")
	}
	d.err = nil
	post("/sources", form, 303)
	if d.action != "add" || d.raw != raw || d.name != "Пример" || d.interval != 30 {
		t.Fatal("добавление подписки")
	}
	body = post("/sources", form+"&start=1&return=/sources?state=paused", 303)
	if d.action != "poll" || d.id != 7 || d.revision != 1 || d.now != s.now().UnixMilli() || strings.Contains(body, `value="paused" selected`) || !strings.Contains(body, "отложено до") {
		t.Fatal("не выполнена первая проверка")
	}
	d.inserted = false
	d.rows = []store.DirectFeed{{ID: 7, Revision: 6, Name: "История", State: "retired"}}
	body = post("/sources", form+"&start=1&return=/sources?state=active", 303)
	if d.action != "add" || !strings.Contains(body, "№7") || !strings.Contains(body, "уже") || !strings.Contains(body, "/feeds/7/restore") {
		t.Fatal("для дубля отменённой подписки нужно показать её, но не восстанавливать")
	}
	post("/feeds/7/edit", "revision=3&name=Лента&interval_minutes=5", 303)
	if d.action != "edit" || d.name != "Лента" || d.interval != 5 || d.id != 7 || d.revision != 3 {
		t.Fatal("изменение настроек")
	}
	for _, action := range []string{"enable", "pause", "retire", "unblock", "poll"} {
		fields := "revision=4&return=/sources?state=active"
		if action == "poll" || action == "unblock" {
			fields += "&confirm=1"
		}
		body := post("/feeds/8/"+action, fields, 303)
		if d.action != action || d.id != 8 || d.revision != 4 || d.now != s.now().UnixMilli() || !strings.Contains(body, `value="active" selected`) {
			t.Fatal("действие или возврат к отбору", action)
		}
		if action == "poll" && !strings.Contains(body, "отложено до") {
			t.Fatal("не показана отсрочка ручной проверки")
		}
	}
	change := "revision=6&confirm=1&feed_url=" + url.QueryEscape(raw)
	body = post("/feeds/7/replace", change, 303)
	if d.action != "replace" || d.id != 7 || d.revision != 6 || d.raw != raw || !strings.Contains(body, "№10") {
		t.Fatal("не подтверждена смена адреса")
	}
	d.err = store.ErrConflict
	post("/feeds/7/replace", change, 409)
	post("/feeds/7/pause", "revision=5", 409)
	body = post("/feeds/7/restore", "revision=5&feed_url="+url.QueryEscape(raw), 409)
	if !strings.Contains(body, "прежний адрес") || !strings.Contains(body, `href="/sources"`) {
		t.Fatal("конфликт при восстановлении должен объяснять проверку прежнего адреса")
	}
	d.err = store.ErrInvalid
	body = post("/feeds/7/restore", "revision=6&feed_url="+url.QueryEscape(raw), 422)
	if !strings.Contains(body, `action="/feeds/7/restore"`) || !strings.Contains(body, `name="revision" value="6"`) || strings.Contains(body, `name="name"`) {
		t.Fatal("повторное восстановление требует только адреса и исходной ревизии")
	}
	d.err = nil
	post("/feeds/7/restore", "revision=6&feed_url="+url.QueryEscape(raw), 303)
	if d.action != "restore" || d.id != 7 || d.revision != 6 || d.raw != raw {
		t.Fatal("явное восстановление подписки")
	}
}
