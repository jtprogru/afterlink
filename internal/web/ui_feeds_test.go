package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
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
	s, db := coreServer(t)
	api := feedAPI(t, s)
	source := url.Values{"name": {"Пример"}, "question": {"Сеть"}, "home_url": {"https://habr.com/"}, "host": {"habr.com"}, "path_prefix": {"/ru/"}, "feed_url": {"https://rss.example/private-marker"}}
	source.Set("interval_minutes", "4")
	api("/sources", source.Encode(), 422)
	source.Set("interval_minutes", "30")
	api("/sources", source.Encode(), 200)
	for i := 1; i <= 10; i++ {
		api("/sources/1/subscriptions", fmt.Sprintf("revision=%d&feed_url=https://rss.example/private-marker/%d", i, i), 200)
	}
	api("/sources/1/subscriptions", "revision=1&feed_url=https://rss.example/rss", 409)
	for _, path := range []string{"/sources?bindings_1=0", "/sources?page=0", "/sources?size=20", "/inbox?size=11", "/inbox?size=10&size=10", "/inbox?subscriptions=0", "/inbox?reaction=like"} {
		api(path, "", 422)
	}
	body := api("/sources?size=10&bindings_1=2&q=сеть&state=paused", "", 200)
	if !strings.Contains(body, `"ID":"11"`) || strings.Count(body, `"FeedID":`) != 1 || !strings.Contains(body, "rss.example") {
		t.Fatal(body)
	}
	api("/subscriptions/1/enable", "revision=1", 200)
	api("/subscriptions/1/pause", "revision=1", 409)
	api("/feeds/1/poll", "revision=2", 422)
	api("/subscriptions/1/pause", "revision=2", 200)
	api("/feeds/1/interval", "revision=3&interval_minutes=60", 200)
	api("/feeds/1/unblock", "revision=4", 422)
	api("/subscriptions/1/retire", "revision=4", 200)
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
	for n := 1; n <= 21; n++ {
		_, err := db.Writer.Exec(`INSERT INTO discoveries(discovery_id,identity,url,title,decision,first_seen_at,last_seen_at) VALUES(?1,'article:habr.com:'||?1,'https://habr.com/ru/articles/'||?1||'/','Пример','new',3,4); INSERT INTO feed_keys VALUES(1,'post:'||?1,'a'||?1),(2,'post:'||?1,'a'||?1); INSERT INTO discovery_origins VALUES(?1,1,1,'post:'||?1,3,4),(?1,2,2,'post:'||?1,4,4)`, n)
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, tt := range []struct {
		path              string
		page, size, count int
		first             string
		more              bool
	}{{"", 1, 20, 20, "21", true}, {"?page=2", 2, 20, 1, "1", false}, {"?size=10&sort=published&page=2&subscription_id=1&q=пример", 2, 10, 10, "11", true}, {"?size=10&page=999", 3, 10, 1, "1", false}, {"?size=25", 1, 25, 21, "21", false}} {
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
		d := got.Data
		if d.Paging.Page != tt.page || d.Paging.Size != tt.size || d.Paging.HasNext != tt.more || len(d.Items) != tt.count || d.Items[0].ID != tt.first || len(d.Items[0].Feeds) != 2 || d.Items[0].Feeds[1].FirstSeen != 4 {
			t.Fatal(tt.path, body)
		}
	}
	api("/inbox/1/skip", "decision=new", 200)
	api("/inbox/1/save", "decision=new", 409)
	api("/inbox/1/restore", "decision=skipped", 200)
	api("/inbox/1/save", "decision=new", 200)
	var count int
	if err := db.DB.QueryRow("SELECT count(*) FROM jobs").Scan(&count); err != nil || count != 0 {
		t.Fatal(err, count)
	}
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
	_, db, id, _ := cardFixture(t)
	var subs []store.LibrarySubscription
	for i := 1; i <= 26; i++ {
		subs = append(subs, store.LibrarySubscription{ID: int64(i), Name: fmt.Sprintf("Лента %d", i)})
	}
	h, err := NewReadOnly(feedReader{localReader{db}, id, subs}, coreHost)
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
