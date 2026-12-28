//go:build slice

package web

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/jtprogru/afterlink/internal/httpclient"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

type standLibrary struct {
	feedReader
	DirectFeeds
	Intake
}

type appLibrary struct {
	standLibrary
	processingStore
	action string
}

func (*appLibrary) Processing(context.Context, int64, int64) (store.Processing, error) {
	return store.Processing{}, nil
}

func (a *appLibrary) RequiresArticleSeq() bool { return false }
func (a *appLibrary) QueueArticle(_ context.Context, _ source.ArticleID, mode string, _, _ int64, _ ...int64) (int64, error) {
	a.action = mode
	return 1, nil
}
func (a *appLibrary) QueueRebuild(_ context.Context, _ source.ArticleID, _ int64, _ ...int64) (int64, error) {
	a.action = "rebuild"
	return 1, nil
}
func (a *appLibrary) SaveBrowserHTML(_ context.Context, _ source.ArticleID, expected int64, raw []byte, _ ...int64) (int64, error) {
	if expected != 0 || string(raw) != cardHTML {
		return 0, store.ErrConflict
	}
	a.action = "browser"
	return 99, nil
}

func TestNewInstalled(t *testing.T) {
	db, id, path := sampleReader(t)
	feeds := &directFeedSpy{rows: []store.DirectFeed{{ID: 9, Host: "news.example", State: "paused", IntervalMinutes: 30}}}
	lib := &appLibrary{standLibrary: standLibrary{
		feedReader:  feedReader{db, id, []store.LibrarySubscription{{ID: 9, Name: "news.example"}}},
		DirectFeeds: feeds, Intake: &intakeSpy{t: t},
	}}
	if _, err := NewInstalled(lib, &httpclient.Client{Transport: http.DefaultTransport}, coreHost, false); err == nil {
		t.Fatal("установка не должна принимать подменный транспорт")
	}
	client := &httpclient.Client{Policy: httpclient.DefaultPolicy()}
	app, err := NewInstalled(lib, client, coreHost, false)
	if err != nil {
		t.Fatal(err)
	}
	for route, want := range map[string][]string{
		"/":                       {`href="/sources"`, `href="/processing"`, `action="/articles"`},
		"/catalog":                {"Из лент", "news.example · №9"},
		path + "?return=/sources": {"Из лент", "К подпискам", `id="process"`},
		"/sources":                {"Проверка ленты обращается к издателю", "раз в минуту", "Проверить сейчас", "news.example · №9", "На паузе", "/feeds/9/enable"},
		"/inbox?state=all&subscription_id=9&page=2": {"По ленте", "Из лент", `action="/inbox/2/save"`},
		"/search?q=go&subscription_id=9":            {"Проиндексировано документов: 1", "Из лент"},
		"/processing":                               {"make docker-worker-up", "make docker-work-once", "make docker-schedule-once", "/static/live.js"},
	} {
		body := coreResponse(t, app, coreRequest("GET", route, nil), 200).Body.String()
		for _, text := range want {
			if !strings.Contains(body, text) {
				t.Errorf("%s: нет %q", route, text)
			}
		}
		for _, text := range []string{"Тестовая библиотека", "стенда", "удалятся", "имитируются", "Не вводите личные", "Только чтение", "Нет сигнала", "без обработчика", "--data-dir", "FLAT"} {
			if strings.Contains(body, text) {
				t.Errorf("%s: показано %q", route, text)
			}
		}
	}
	cookie, csrf, _ := coreSession(t, app)
	feeds.err = errors.New("PRIVATE")
	r := coreRequest("POST", "/feeds/9/enable", strings.NewReader("csrf="+csrf+"&revision=1"))
	r.AddCookie(cookie)
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	body := coreResponse(t, app, r, 503).Body.String()
	if strings.Contains(body, "тестовую") || strings.Contains(body, "PRIVATE") {
		t.Fatal("неверное сообщение об ошибке библиотеки")
	}
	app.(*Server).reader = unavailableReader{lib}
	body = coreResponse(t, app, coreRequest("GET", "/search", nil), 503).Body.String()
	if !strings.Contains(body, "make docker-search-status") || strings.Contains(body, "--data-dir") || strings.Contains(body, "PRIVATE") {
		t.Fatal("неверная подсказка о проверке индекса")
	}
	app, err = NewInstalled(lib, client, coreHost, true)
	if err != nil {
		t.Fatal(err)
	}
	body = coreResponse(t, app, coreRequest("GET", "/processing", nil), 200).Body.String()
	if !strings.Contains(body, "запущен с обработчиком") || strings.Contains(body, "make docker-worker-up") {
		t.Fatal("не учтён встроенный обработчик")
	}
}

func TestFeedStand(t *testing.T) {
	db, id, path := sampleReader(t)
	r := standLibrary{feedReader: feedReader{db, id, []store.LibrarySubscription{{ID: 9, Name: "Новости"}}}, Intake: &intakeSpy{t: t}}
	if _, err := NewFeedStand(r, &httpclient.Client{}, coreHost); err == nil {
		t.Fatal("нужен явный транспорт")
	}
	lib := &appLibrary{standLibrary: r}
	app, err := NewDirect(lib, &httpclient.Client{Policy: httpclient.DefaultPolicy()}, coreHost, false)
	if err != nil {
		t.Fatal(err)
	}
	body := coreResponse(t, app, coreRequest("GET", "/", nil), 200).Body.String()
	if strings.Contains(body, "имитируются") || !strings.Contains(body, "Проверка ленты обращается к издателю") || !strings.Contains(body, "При остановке стенда данные удалятся") {
		t.Fatal("неверное предупреждение о сети")
	}
	for _, route := range []string{path, "/processing"} {
		page := coreResponse(t, app, coreRequest("GET", route, nil), 200).Body.String()
		if !strings.Contains(page, `href="/processing"`) || strings.Contains(page, "--data-dir") || strings.Contains(page, "Нет сигнала") {
			t.Fatal("неверная навигация", route)
		}
	}
	appCookie, token, _ := coreSession(t, app)
	coreResponse(t, app, cardPost(path, appCookie, "", "process", ""), 403)
	coreResponse(t, app, cardUpload(t, path, appCookie, token, "not HTML", ""), 422)
	if lib.action != "" {
		t.Fatal("запись до проверки")
	}
	coreResponse(t, app, cardPost(path, appCookie, token, "process", ""), 303)
	if lib.action != "process" {
		t.Fatal("нет постановки")
	}
	w := coreResponse(t, app, cardUpload(t, path, appCookie, token, cardHTML, "/processing"), 303)
	if lib.action != "browser" || !strings.Contains(w.Header().Get("Location"), "snapshot_id=99") {
		t.Fatal("нет перехода к новой редакции")
	}
	client := &httpclient.Client{Transport: http.DefaultTransport, Policy: httpclient.DefaultPolicy()}
	s, err := NewFeedStand(r, client, coreHost)
	if err != nil {
		t.Fatal(err)
	}
	for _, route := range []string{"/", "/catalog", path, "/inbox?state=all&subscription_id=9&page=2", "/search?q=go&subscription_id=9"} {
		body := coreResponse(t, s, coreRequest("GET", route, nil), 200).Body.String()
		for _, hidden := range []string{`href="/processing`, `action="` + path + `/jobs`, `action="` + path + `/html`, `Только чтение`, `/static/live.js`, `FLAT`, `Управлять источниками`, `При включённом расписании`} {
			if strings.Contains(body, hidden) {
				t.Errorf("%s: лишнее действие %s", route, hidden)
			}
		}
		for _, want := range []string{`href="/sources"`, `Подписки`, `Тестовая библиотека`, `href="/inbox"`} {
			if !strings.Contains(body, want) {
				t.Errorf("%s: нет %s", route, want)
			}
		}
		if strings.HasPrefix(route, "/inbox") {
			for _, want := range []string{`action="/inbox/2/save"`, `action="/inbox/2/skip"`, `action="/inbox/3/restore"`, `Новости · №9`, `id="effect-2"`} {
				if !strings.Contains(body, want) {
					t.Errorf("нет %s", want)
				}
			}
		}
	}
	cookie, csrf, _ := coreSession(t, s)
	for _, url := range []string{"/processing", "/sources/1/subscriptions", "/subscriptions/1/enable", path + "/jobs"} {
		req := coreRequest("POST", url, strings.NewReader("csrf="+csrf))
		req.AddCookie(cookie)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		coreResponse(t, s, req, 404)
	}
}
