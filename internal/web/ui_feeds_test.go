package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/jtprogru/afterlink/internal/httpclient"
	"github.com/jtprogru/afterlink/internal/store"
)

func feedAPI(t *testing.T, s *Server) func(string, string, int) string {
	t.Helper()
	const prefix = "/api/ui/v1"
	session := coreResponse(t, s, coreRequest("GET", prefix+"/bootstrap", nil), 200)
	var b struct{ CSRF string }
	if err := json.Unmarshal(session.Body.Bytes(), &b); err != nil {
		t.Fatal(err)
	}
	return func(path, fields string, status int) string {
		t.Helper()
		method := "GET"
		if fields != "" {
			method = "POST"
		}
		r := coreRequest(method, prefix+path, strings.NewReader(fields))
		r.AddCookie(session.Result().Cookies()[0])
		r.Header.Set("Origin", "http://"+coreHost)
		r.Header.Set("Sec-Fetch-Site", "same-origin")
		r.Header.Set("X-CSRF-Token", b.CSRF)
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := coreResponse(t, s, r, status)
		body := w.Body.String()
		if !json.Valid(w.Body.Bytes()) || strings.Contains(body, "private-marker") || w.Header().Get("Location") != "" {
			t.Fatal("небезопасный ответ", path)
		}
		return body
	}
}

func TestUIFeedsSourcesAndInbox(t *testing.T) {
	s, m := sectionServer(t)
	api := feedAPI(t, s)
	source := url.Values{"name": {"Пример"}, "question": {"Сеть"}, "home_url": {"https://habr.com/"}, "host": {"habr.com"}, "path_prefix": {"/ru/"}, "feed_url": {"https://rss.example/private-marker"}}
	source.Set("interval_minutes", "4")
	api("/sources", source.Encode(), 422)
	source.Set("interval_minutes", "30")
	api("/sources", source.Encode(), 200)
	if len(m.created) != 1 || m.created[0].Question != "Сеть" || m.created[0].FeedURL != source.Get("feed_url") || m.created[0].IntervalMinutes != 30 {
		t.Fatal("неверный источник", m.created)
	}
	for i := 1; i <= 10; i++ {
		api("/sources/1/subscriptions", fmt.Sprintf("revision=%d&feed_url=https://rss.example/private-marker/%d", i, i), 200)
	}
	api("/sources/1/subscriptions", "revision=1&feed_url=https://rss.example/rss", 409)
	if m.attached != 11 {
		t.Fatal("число подключений", m.attached)
	}
	m.rule = store.SourceRule{ID: 1, Revision: 11, SourceInput: m.created[0]}
	for id := int64(1); id <= 11; id++ {
		m.rule.Subscriptions = append(m.rule.Subscriptions, store.Subscription{ID: id, FeedID: id, Revision: 1, State: "paused", URL: fmt.Sprintf("https://rss.example/private-marker/%d", id)})
	}
	for _, path := range []string{"/sources?bindings_1=0", "/sources?page=0", "/sources?size=20", "/inbox?size=11", "/inbox?size=10&size=10", "/inbox?subscriptions=0", "/inbox?reaction=like"} {
		api(path, "", 422)
	}
	body := api("/sources?size=10&bindings_1=2&q=сеть&state=paused", "", 200)
	if !strings.Contains(body, `"ID":"11"`) || strings.Count(body, `"FeedID":`) != 1 || !strings.Contains(body, "rss.example") {
		t.Fatal(body)
	}
	m.changes = []subscriptionChange{{1, "enable", nil}, {1, "pause", store.ErrConflict}, {2, "pause", nil}, {4, "retire", nil}}
	api("/subscriptions/1/enable", "revision=1", 200)
	api("/subscriptions/1/pause", "revision=1", 409)
	api("/feeds/1/poll", "revision=2", 422)
	api("/subscriptions/1/pause", "revision=2", 200)
	api("/feeds/1/interval", "revision=3&interval_minutes=60", 200)
	api("/feeds/1/unblock", "revision=4", 422)
	api("/subscriptions/1/retire", "revision=4", 200)
	if m.interval != 60 {
		t.Fatal("интервал ленты", m.interval)
	}
	m.rule.Subscriptions[0].State = "retired"
	for _, path := range []string{"/sources", "/sources?state=paused"} {
		body = api(path, "", 200)
		if strings.Count(body, `"FeedID":`) != 10 || strings.Contains(body, `"FeedID":"1"`) || !strings.Contains(body, `"Archived":1`) {
			t.Fatal("отсоединённая подписка попала в текущие", path)
		}
	}
	body = api("/sources?state=retired&q=сеть", "", 200)
	if strings.Count(body, `"FeedID":`) != 1 || !strings.Contains(body, `"FeedID":"1"`) {
		t.Fatal("в архиве должна быть только отсоединённая подписка")
	}
	origins := []store.DiscoveryOrigin{
		{LibrarySubscription: store.LibrarySubscription{ID: 1}, FirstSeen: 3},
		{LibrarySubscription: store.LibrarySubscription{ID: 2}, FirstSeen: 4},
	}
	for _, tt := range []struct {
		path                     string
		filter                   store.InboxFilter
		page, size, count, first int
		more                     bool
	}{
		{"", store.InboxFilter{Page: 1, Sort: "seen"}, 1, 20, 20, 21, true},
		{"?page=2", store.InboxFilter{Page: 2, Sort: "seen"}, 2, 20, 1, 1, false},
		{"?size=10&sort=published&page=2&subscription_id=1&q=пример", store.InboxFilter{Page: 2, Size: 10, Sort: "published", SubscriptionID: 1, Query: "пример"}, 2, 10, 10, 11, true},
		{"?size=10&page=999", store.InboxFilter{Page: 999, Size: 10, Sort: "seen"}, 3, 10, 1, 1, false},
		{"?size=25", store.InboxFilter{Page: 1, Size: 25, Sort: "seen"}, 1, 25, 21, 21, false},
	} {
		m.page = store.InboxPage{Page: tt.page, More: tt.more}
		for i := range tt.count {
			m.page.Items = append(m.page.Items, store.Discovery{ID: int64(tt.first - i), Title: "Пример", Decision: "new", Feeds: origins})
		}
		var got struct {
			Data struct {
				Paging struct {
					Page, Size int
					HasNext    bool
				}
				Items []struct {
					ID    string
					Feeds []struct {
						ID        string
						FirstSeen int64
					}
				}
			}
		}
		body := api("/inbox"+tt.path, "", 200)
		if err := json.Unmarshal([]byte(body), &got); err != nil {
			t.Fatal(err)
		}
		tt.filter.State, tt.filter.WithOrigins = "new", true
		if m.filter != tt.filter {
			t.Fatal(tt.path, m.filter)
		}
		d := got.Data
		if d.Paging.Page != tt.page || d.Paging.Size != tt.size || d.Paging.HasNext != tt.more || len(d.Items) != tt.count || d.Items[0].ID != strconv.Itoa(tt.first) {
			t.Fatal(tt.path, body)
		}
		if feeds := d.Items[0].Feeds; len(feeds) != 2 || feeds[0].ID != "1" || feeds[1].ID != "2" || feeds[1].FirstSeen != 4 {
			t.Fatal(tt.path, body)
		}
	}
	m.decisions = []discoveryDecision{{1, "new", "skip", nil}, {1, "new", "save", store.ErrConflict}, {1, "skipped", "restore", nil}, {1, "new", "save", nil}}
	api("/inbox/1/skip", "decision=new", 200)
	api("/inbox/1/save", "decision=new", 409)
	api("/inbox/1/restore", "decision=skipped", 200)
	api("/inbox/1/save", "decision=new", 200)
}

type uiFeedSpy struct{ *directFeedSpy }

func (d uiFeedSpy) FeedGate(store.FeedLease) httpclient.Gate { return d }

func TestUIFeedsDirect(t *testing.T) {
	spy := &directFeedSpy{inserted: true}
	s := directFeedServer(t, spy)
	s.direct = uiFeedSpy{spy}
	api := feedAPI(t, s)
	for id := int64(1); id <= 22; id++ {
		state := "active"
		if id%2 == 0 {
			state = "paused"
		}
		spy.rows = append(spy.rows, store.DirectFeed{ID: id, SubscriptionID: id + 100, Revision: 9007199254740993, State: state, Name: "Новости", Host: "rss.example"})
	}
	spy.rows[0].State = "retired"
	body := api("/sources?size=10&q=новости", "", 200)
	if !strings.Contains(body, `"Archived":1`) || !strings.Contains(body, `"Total":21`) || !strings.Contains(body, `"ID":"11"`) || strings.Contains(body, `"ID":"1"`) {
		t.Fatal("архив нужно исключить до разбивки на страницы")
	}
	body = api("/sources?state=retired&size=10&page=3", "", 200)
	if !strings.Contains(body, `"Total":1`) || !strings.Contains(body, `"ID":"1"`) || !strings.Contains(body, `"SubscriptionID":"101"`) || strings.Count(body, `"Revision":`) != 1 {
		t.Fatal("неверный состав архива")
	}
	spy.rows[0].State = "active"
	body = api("/sources?state=paused&size=10&page=2&q=новости", "", 200)
	if strings.Count(body, `"Revision":"9007199254740993"`) != 1 || !strings.Contains(body, `"ID":"22"`) {
		t.Fatal(body)
	}
	for _, action := range []string{"poll", "import", "unblock", "replace"} {
		api("/feeds/1/"+action, "revision=1", 422)
	}
	api("/sources", "feed_url=https://rss.example/private-marker/*", 422)
	api("/sources/discover", "blog_url=https://rss.example/?token=private-marker", 422)
	if spy.action != "" {
		t.Fatal(spy.action)
	}
	tr := &blogTransport{status: 200, body: `<a href="/blog.rss">RSS</a><a href="/blog.atom">Atom</a><a href="/blog.atom?token=private-marker">Secret</a>`}
	s.client.Transport = tr
	body = api("/sources/discover", "blog_url=https://www.toptal.com/developers/blog/*", 200)
	if !strings.Contains(body, `"Candidates":["https://www.toptal.com/blog.rss","https://www.toptal.com/blog.atom"]`) || spy.action != "" {
		t.Fatal(body)
	}
	tr.body = `<a href="/blog.rss">RSS</a>`
	body = api("/sources/discover", "blog_url=https://www.toptal.com/developers/blog", 200)
	if !strings.Contains(body, `"Candidates":["https://www.toptal.com/blog.rss"]`) {
		t.Fatal(body)
	}
	tr.body = `<html></html>`
	api("/sources/discover", "blog_url=https://www.toptal.com/developers/blog", 422)
	tr.status = 429
	api("/sources/discover", "blog_url=https://www.toptal.com/developers/blog", 429)
	const feed = "feed_url=https://rss.example/private-marker?token=private-marker"
	api("/sources", feed, 200)
	if spy.action != "add" {
		t.Fatal(spy.action)
	}
	api("/sources", feed+"&start=1", 200)
	if spy.action != "poll" {
		t.Fatal(spy.action)
	}
	spy.inserted = false
	if !strings.Contains(api("/sources", feed+"&start=1", 200), "уже есть") || spy.action != "add" {
		t.Fatal("дубль не должен запускать опрос")
	}
	spy.err = store.ErrInvalid
	api("/sources", feed, 422)
	spy.err = store.ErrConflict
	api("/feeds/1/restore", feed+"&revision=1", 409)
	spy.err = nil
	const revision = "revision=9007199254740993"
	for _, tt := range []struct{ action, fields, want string }{
		{"edit", "&name=Подписка&interval_minutes=42", "edit"},
		{"restore", "&" + feed, "restore"},
		{"replace", "&confirm=1&" + feed, "replace"},
		{"poll", "&confirm=1", "poll"},
		{"unblock", "&confirm=1", "unblock"},
		{"enable", "", "enable"}, {"pause", "", "pause"}, {"retire", "", "retire"},
		{"import", "&confirm=1", "poll"},
	} {
		spy.action = ""
		api("/feeds/1/"+tt.action, revision+tt.fields, 200)
		if spy.action != tt.want || spy.revision != 9007199254740993 {
			t.Fatal(tt.action, spy.action, spy.revision)
		}
	}
	spy.action = ""
	for _, row := range []store.DirectFeed{{State: "priming"}, {State: "active", URLMask: true}, {State: "active", BlockedReason: "HTTP 403"}, {State: "paused"}, {State: "retired"}} {
		row.ID, row.Revision = 1, 9007199254740993
		spy.rows[0] = row
		api("/feeds/1/import", revision+"&confirm=1", 409)
	}
	if spy.action != "" {
		t.Fatal("недопустимый импорт дошёл до опроса")
	}
}

func TestUIFeedsReactions(t *testing.T) {
	s, spy := reactionFixture(t, true, false)
	api := feedAPI(t, s)
	api("/inbox?size=50&reaction=dislike&state=all", "", 200)
	if spy.filter.Reaction != "dislike" {
		t.Fatal(spy.filter)
	}
	api("/inbox/3/reaction", "reaction=none", 422)
	api("/inbox/3/reaction", "expected=dislike&reaction=none", 200)
	if spy.calls != 1 || spy.reaction != "none" {
		t.Fatal(spy.calls)
	}
	spy.err = store.ErrConflict
	api("/inbox/3/reaction", "expected=like&reaction=dislike", http.StatusConflict)
}

func TestUIFeedsReadOnlyOptions(t *testing.T) {
	reader, id, _ := sampleReader(t)
	var subs []store.LibrarySubscription
	for i := 1; i <= 26; i++ {
		subs = append(subs, store.LibrarySubscription{ID: int64(i), Name: fmt.Sprintf("Лента %d", i)})
	}
	h, err := NewReadOnly(feedReader{reader, id, subs}, coreHost)
	if err != nil {
		t.Fatal(err)
	}
	api := feedAPI(t, h.(*Server))
	body := api("/inbox?size=20&state=all&subscription_id=9&page=2&subscriptions=2", "", 200)
	var result struct {
		Data struct {
			Subscriptions  []uiFeedOption
			SubscriptionID string
			Items          []uiFinding
		}
	}
	if err := json.Unmarshal([]byte(body), &result); err != nil {
		t.Fatal(err)
	}
	d := result.Data
	if len(d.Subscriptions) != 1 || d.Subscriptions[0].ID != "26" || d.SubscriptionID != "9" || len(d.Items) != 3 || len(d.Items[0].Feeds) != 26 || d.Items[0].Decision != "skipped" || d.Items[0].ArticleID != string(id) || strings.Contains(body, "javascript:") {
		t.Fatal("страница вариантов не должна обрезать происхождения или подменять решение")
	}
	api("/sources", "", 404)
	api("/inbox/1/save", "decision=new", 403)
	api("/inbox/1/reaction", "expected=none&reaction=like", 403)
}
