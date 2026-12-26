package web

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/jtprogru/afterlink/internal/search"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
	"github.com/jtprogru/afterlink/internal/worker"
)

type unavailableReader struct{ Reader }

func (unavailableReader) Find(context.Context, url.Values) (search.Results, error) {
	return search.Results{}, errors.New("PRIVATE")
}
func (unavailableReader) ReadArtifact(context.Context, store.Artifact) ([]byte, error) {
	return nil, fs.ErrNotExist
}
func (unavailableReader) Health(context.Context) error { return errors.New("PRIVATE") }

func TestReadOnly(t *testing.T) {
	original, db, id, path := cardFixture(t)
	cookie, token, _ := coreSession(t, original)
	raw := strings.ReplaceAll(cardHTML, `<img src="`+cardImage+`" alt="Схема">`, "")
	coreResponse(t, original, cardUpload(t, path, cookie, token, raw, ""), 303)
	if _, err := worker.New(db, original.client).Once(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := search.Rebuild(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	local := localReader{db}
	h, err := NewReadOnly(struct{ Reader }{local}, coreHost)
	if err != nil {
		t.Fatal(err)
	}
	s := h.(*Server)
	for _, route := range []string{"/", "/catalog", "/collection", path, path + "/read", "/search?q=Пример"} {
		body := coreResponse(t, s, coreRequest("GET", route, nil), 200).Body.String()
		if !strings.Contains(body, "Только чтение") {
			t.Fatal("не обозначен режим", route)
		}
		for _, hidden := range []string{`href="/processing`, `href="/sources`, `href="/inbox`, `action="/articles`, `id="subscription_id"`, `/static/live.js`, `--data-dir`} {
			if strings.Contains(body, hidden) {
				t.Fatal(route, hidden)
			}
		}
	}
	if got := coreResponse(t, s, coreRequest("GET", path+"/files/html", nil), 200).Body.String(); got != raw {
		t.Fatal("изменён файл")
	}
	for _, route := range []string{"/sources", "/inbox", "/processing"} {
		coreResponse(t, s, coreRequest("GET", route, nil), 404)
	}
	for _, route := range []string{articlesAPIPath, "/articles", path + "/html", path + "/jobs", "/feeds/1/poll"} {
		coreResponse(t, s, coreRequest("POST", route, nil), 403)
	}
	cookie, token, _ = coreSession(t, s)
	theme := func(csrf string) *http.Request {
		r := coreRequest("POST", "/theme", strings.NewReader("csrf="+csrf+"&theme=dark&return=/catalog"))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.AddCookie(cookie)
		return r
	}
	coreResponse(t, s, theme("bad"), 403)
	coreResponse(t, s, theme(token), 303)
	r := coreRequest("GET", "/", nil)
	r.Host = "example.org"
	coreResponse(t, s, r, 400)
	r = coreRequest("GET", "/", nil)
	r.RemoteAddr = "192.0.2.1:8000"
	coreResponse(t, s, r, 403)
	before, err := db.Card(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	s.reader = unavailableReader{local}
	for _, route := range []string{"/search?q=abc", "/healthz"} {
		if strings.Contains(coreResponse(t, s, coreRequest("GET", route, nil), 503).Body.String(), "PRIVATE") {
			t.Fatal("показана внутренняя ошибка")
		}
	}
	coreResponse(t, s, coreRequest("GET", path+"/read", nil), 409)
	coreResponse(t, s, coreRequest("GET", path, nil), 200)
	after, err := db.Card(t.Context(), id)
	if err != nil || before.Status != after.Status || after.Status == "check" {
		t.Fatal("просмотр изменил состояние", err)
	}
}

type feedReader struct {
	Reader
	id   source.ArticleID
	subs []store.LibrarySubscription
}

func (r feedReader) Library(ctx context.Context) (store.Library, error) {
	l, err := r.Reader.Library(ctx)
	if err == nil {
		l.Subscriptions = r.subs
		l.Articles[0].Subscriptions = r.subs
	}
	return l, err
}

func (r feedReader) Card(ctx context.Context, id source.ArticleID) (store.ArticleCard, error) {
	c, err := r.Reader.Card(ctx, id)
	c.Subscriptions = r.subs
	return c, err
}

func (r feedReader) Find(_ context.Context, v url.Values) (search.Results, error) {
	if v.Get("subscription_id") != "9" {
		return search.Results{}, store.ErrInvalid
	}
	return search.Results{Coverage: search.Coverage{Documents: 1}, Subscriptions: r.subs, Hits: []search.Hit{{ID: r.id, Origins: "FLAT", Subscriptions: r.subs}}}, nil
}

func (r feedReader) Inbox(_ context.Context, f store.InboxFilter) (store.InboxPage, error) {
	p := store.InboxPage{Subscriptions: r.subs, Page: 1}
	if f.State == "new" {
		return p, nil
	}
	if f.SubscriptionID != 9 || f.State != "all" || f.Page != 2 {
		return p, store.ErrInvalid
	}
	d := store.Discovery{ID: 1, ArticleID: r.id, Decision: "skipped", URL: "https://habr.com/ru/articles/42/", Origins: "FLAT"}
	for i, sub := range r.subs {
		d.Feeds = append(d.Feeds, store.DiscoveryOrigin{LibrarySubscription: sub, FirstSeen: int64(i+1) * 1000, LastSeen: int64(i+4) * 1000})
		if sub.ID == 9 {
			d.Feeds[i].FirstSeen, d.Feeds[i].LastSeen = 0, 0
		}
	}
	p.Page = f.Page
	p.Items = []store.Discovery{d, {ID: 2, Decision: "new", Supported: true, URL: "https://habr.com/ru/articles/43/"}, {ID: 3, Decision: "skipped", URL: "javascript:alert(1)"}}
	return p, nil
}

func TestReadOnlyFeedOrigins(t *testing.T) {
	_, db, id, path := cardFixture(t)
	r := feedReader{localReader{db}, id, []store.LibrarySubscription{{ID: 7, Name: "Хабр, <Go>"}, {ID: 9, Name: "Хабр, <Go>"}, {ID: 12, Name: "Архив"}}}
	h, err := NewReadOnly(r, coreHost)
	if err != nil {
		t.Fatal(err)
	}
	s := h.(*Server)
	const inbox = "/inbox?state=all&subscription_id=9&page=2"
	for _, route := range []string{"/catalog?subscription_id=9", path, "/search?q=go&subscription_id=9", inbox} {
		t.Run(route, func(t *testing.T) {
			body := coreResponse(t, s, coreRequest("GET", route, nil), 200).Body.String()
			want := []string{`href="/inbox"`, "Из лент", `Хабр, &lt;Go&gt; · №7</a>`, `Хабр, &lt;Go&gt; · №9</a>`, `<summary>Ещё 1</summary>`, `Архив · №12</a>`}
			if route != path {
				want = append(want, `name="subscription_id"`, `value="9" selected>Хабр, &lt;Go&gt; · №9`, `value="7"`)
			}
			if route == inbox {
				want = append(want, `href="/inbox?state=all&amp;subscription_id=9"`, `<summary>Подробности</summary>`,
					"00:00:01 UTC", "00:00:06 UTC", "№9: первое наблюдение: неизвестно, последнее наблюдение: неизвестно", `rel="noopener noreferrer"`, withReturn(path, inbox), `href="/inbox?page=1&amp;state=all&amp;subscription_id=9"`)
			} else {
				want = append(want, `href="/catalog?subscription_id=9"`)
			}
			for _, text := range want {
				if !strings.Contains(body, text) {
					t.Errorf("нет %q", text)
				}
			}
			for _, hidden := range []string{"FLAT", `href="/sources`, `action="/inbox/`, `Сохранится ссылка`, "javascript:", "live.js"} {
				if strings.Contains(body, hidden) {
					t.Errorf("показано %q", hidden)
				}
			}
		})
	}
	if body := coreResponse(t, s, coreRequest("GET", "/inbox", nil), 200).Body.String(); strings.Contains(body, "/sources") {
		t.Error("переход к недоступным источникам")
	}
	coreResponse(t, s, coreRequest("GET", "/inbox?subscription_id=0", nil), 422)
	for _, action := range []string{"save", "skip", "restore"} {
		coreResponse(t, s, coreRequest("POST", "/inbox/2/"+action, nil), 403)
	}
}
