package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jtprogru/afterlink/internal/store"
)

type feedDeleteSpy struct {
	*directFeedSpy
	enabled                         bool
	preview                         store.FeedDeletion
	previewErr, deleteErr, afterErr error
	previews, writes                int
	fingerprint                     string
}

func (d *feedDeleteSpy) FeedDeletionEnabled(context.Context) bool { return d.enabled }

func (d *feedDeleteSpy) PreviewFeedDeletion(_ context.Context, id int64) (store.FeedDeletion, error) {
	d.previews++
	p := d.preview
	p.ID = id
	return p, d.previewErr
}

func (d *feedDeleteSpy) DeleteFeed(_ context.Context, id int64, fingerprint string) (store.FeedDeletion, error) {
	d.writes++
	d.id, d.fingerprint, d.previewErr = id, fingerprint, d.afterErr
	if d.deleteErr == nil {
		d.rows = d.rows[1:]
		d.previewErr = store.ErrNotFound
	}
	return d.preview, d.deleteErr
}

func feedDeleteFixture(t *testing.T) (*Server, *feedDeleteSpy) {
	t.Helper()
	d := &feedDeleteSpy{
		enabled: true,
		directFeedSpy: &directFeedSpy{rows: []store.DirectFeed{
			{ID: 7, State: "retired", Name: "News <RSS>", Host: "news.example"},
			{ID: 8, State: "retired", Name: "Другая"},
			{ID: 9, State: "active"},
		}},
		preview: store.FeedDeletion{
			ID: 7, Name: "News <RSS>", Host: "news.example", Observations: 8, Total: 5,
			Removed: 1, Shared: 1, KeptArticle: 1, KeptSkipped: 1, KeptReaction: 1, Fingerprint: "private-marker",
		},
	}
	s := directFeedServer(t, d.directFeedSpy)
	s.direct = d
	return s, d
}

func feedDeleteFormToken(t *testing.T, body string) string {
	t.Helper()
	token := regexp.MustCompile(`name="token" value="([^"]+)"`).FindStringSubmatch(body)
	if len(token) != 2 || strings.Contains(body, "private-marker") {
		t.Fatal("нет подтверждения или раскрыт отпечаток")
	}
	return token[1]
}

func TestFeedDeletionForm(t *testing.T) {
	s, d := feedDeleteFixture(t)
	cookie, csrf, _ := coreSession(t, s)
	const archive = "/sources?state=retired&q=News"
	const path = "/feeds/7/delete"
	get := func(path string) string { return processingGet(t, s, cookie, path, "", 200).Body.String() }
	if strings.Contains(get("/sources"), "Удалить навсегда") || !strings.Contains(get(archive), `href="/feeds/7/delete?return=`+url.QueryEscape(archive)+`"`) {
		t.Fatal("переход к удалению нужен только в архиве, с возвратом к поиску")
	}
	for _, query := range []string{"?return=/catalog", "?return=/sources", "?return=//example.org", "?token=private-marker"} {
		processingGet(t, s, cookie, path+query, "", 422)
	}
	body := get(path + "?return=" + url.QueryEscape(archive))
	for _, want := range []string{
		"News &lt;RSS&gt;", "news.example", "№7", "Удалится 1 находка", "Наблюдений: 8", "Всего находок: 5",
		"Останутся с другими подписками: 1", "Останутся без подписок: 3", "Со статьёй — 1", "пропущенные — 1", "с отметкой — 1",
		`href="/sources?state=retired&amp;q=News" autofocus`, `method="post" action="/feeds/7/delete"`,
		`name="return" value="/sources?state=retired&amp;q=News"`, `name="csrf" value="` + csrf + `"`,
		`type="checkbox" name="confirm" value="1" required`, "Удалить навсегда",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("нет %q", want)
		}
	}
	token := feedDeleteFormToken(t, body)
	fields := "confirm=1&token=" + token
	post := func(extra string, status int) string {
		t.Helper()
		return coreResponse(t, s, deleteRequest("/feeds/7", cookie, "csrf="+csrf+"&"+fields+extra), status).Body.String()
	}
	coreResponse(t, s, deleteRequest("/feeds/7", cookie, fields), 403)
	for _, extra := range []string{"&return=/sources?state=paused", "&return=/catalog", "&return=//bad.example", "&token=other", "&id=8"} {
		post(extra, 422)
	}
	d.preview = store.FeedDeletion{ID: 7, Host: "news.example", Observations: 8, Fingerprint: "new-private-marker"}
	body = post("", 409)
	fresh := feedDeleteFormToken(t, body)
	if fresh == token || !strings.Contains(body, "Удалится 0 находок") || d.writes != 0 {
		t.Fatal("нужен новый расчёт без повторной записи")
	}
	fields = "confirm=1&token=" + fresh + "&return=" + url.QueryEscape(archive)
	w := coreResponse(t, s, deleteRequest("/feeds/7", cookie, "csrf="+csrf+"&"+fields), 303)
	if w.Header().Get("Location") != archive || d.writes != 1 || d.id != 7 || d.fingerprint != d.preview.Fingerprint {
		t.Fatal("неверный возврат или состав удаления")
	}
	body = get(archive)
	if !strings.Contains(body, "Архив <span>1</span>") || !strings.Contains(body, "В архиве ничего не найдено") {
		t.Fatal("счётчик архива или поиск после удаления")
	}
	post("", 404)
	if d.writes != 1 {
		t.Fatal("повторная запись")
	}
}

func TestUIFeedDeletion(t *testing.T) {
	s, d := feedDeleteFixture(t)
	api := feedAPI(t, s)
	const path = "/feeds/9007199254740993/delete"
	bootstrap := api("/bootstrap", "", 200)
	if !strings.Contains(bootstrap, `"deleteFeed":true`) || !strings.Contains(bootstrap, `"deleteArticle":false`) {
		t.Fatal(bootstrap)
	}
	var got struct {
		Screen string
		Data   struct {
			ID, Name, Host, Token                                                        string
			Observations, Total, Removed, Shared, KeptArticle, KeptSkipped, KeptReaction int64
		}
	}
	body := api(path, "", 200)
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatal(err)
	}
	p := got.Data
	if got.Screen != "feed_delete" || p.ID != "9007199254740993" || p.Name != d.preview.Name || p.Host != d.preview.Host || p.Token == "" ||
		p.Observations != 8 || p.Total != 5 || p.Removed != 1 || p.Shared != 1 || p.KeptArticle != 1 || p.KeptSkipped != 1 ||
		p.KeptReaction != 1 || strings.Contains(body, "Fingerprint") {
		t.Fatal(body)
	}
	fields := "confirm=1&token=" + p.Token
	for _, bad := range []string{"confirm=1", "token=" + p.Token, fields + "&return=/sources", fields + "&csrf=other", fields + "&confirm=1", fields + "&removed=0", fields + "&feed_url=https://rss.example/private-marker"} {
		api(path, bad, 422)
	}
	api(path+"?token=private-marker", "", 422)
	api(path+"?id=7", fields, 422)
	api("/feeds/0/delete", "", 422)
	api("/feeds/7/delete", fields, 409)
	api(path, fields+"x", 409)
	feedAPI(t, s)(path, fields, 409)
	d.enabled = false
	if !strings.Contains(api("/bootstrap", "", 200), `"deleteFeed":false`) {
		t.Fatal("не отключена возможность удаления")
	}
	api(path, "", 503)
	api(path, fields, 503)
	d.enabled = true
	d.preview.Host = "https://news.example/private-marker"
	api(path, "", 503)
	api(path, fields, 503)
	d.preview.Host = "news.example"
	d.preview.Fingerprint = "other-private-marker"
	api(path, fields, 409)
	d.preview.Fingerprint = "private-marker"
	now := s.now()
	s.now = func() time.Time { return now.Add(10 * time.Minute) }
	api(path, fields, 409)
	if d.writes != 0 {
		t.Fatal("запись без согласия на этот состав, сеанс и подписку")
	}
	if err := json.Unmarshal([]byte(api(path, "", 200)), &got); err != nil {
		t.Fatal(err)
	}
	fields = "confirm=1&token=" + got.Data.Token
	body = api(path, fields, 200)
	if !strings.Contains(body, `"target":"/sources?state=retired"`) || d.writes != 1 || d.id != 9007199254740993 || d.fingerprint != "private-marker" {
		t.Fatal(body)
	}
	api(path, fields, 404)
	api(path, "", 404)
}

func TestFeedDeletionErrors(t *testing.T) {
	s, d := feedDeleteFixture(t)
	api := feedAPI(t, s)
	const path = "/feeds/7/delete"
	var preview struct{ Data struct{ Token string } }
	if err := json.Unmarshal([]byte(api(path, "", 200)), &preview); err != nil {
		t.Fatal(err)
	}
	fields := "confirm=1&token=" + preview.Data.Token
	for _, tc := range []struct {
		err    error
		status int
	}{{store.ErrNotFound, 404}, {store.ErrConflict, 409}, {context.DeadlineExceeded, 503}, {errors.New("private-marker"), 503}} {
		d.previewErr = tc.err
		api(path, "", tc.status)
		api(path, fields, tc.status)
	}
	if d.writes != 0 {
		t.Fatal("запись после неудачного расчёта")
	}
	d.previewErr = nil
	for _, tc := range []struct {
		err    error
		status int
	}{{store.ErrConflict, 409}, {store.ErrNotFound, 404}, {context.DeadlineExceeded, 503}, {store.ErrCommitUnknown, 500}} {
		d.deleteErr = tc.err
		body := api(path, fields, tc.status)
		if tc.status == 500 && !strings.Contains(body, `"code":"unknown"`) {
			t.Fatal(body)
		}
	}
	cookie, csrf, _ := coreSession(t, s)
	body := processingGet(t, s, cookie, path, "", 200).Body.String()
	token := feedDeleteFormToken(t, body)
	post := func(status int) string {
		t.Helper()
		return coreResponse(t, s, deleteRequest("/feeds/7", cookie, "csrf="+csrf+"&confirm=1&token="+token), status).Body.String()
	}
	d.deleteErr = store.ErrConflict
	feedDeleteFormToken(t, post(409))
	d.afterErr = store.ErrConflict
	if body := post(409); !strings.Contains(body, "не в архиве") || strings.Contains(body, `name="token"`) {
		t.Fatal("нельзя подтверждать удаление восстановленной подписки")
	}
	d.deleteErr = store.ErrCommitUnknown
	for _, tc := range []struct {
		err  error
		text string
	}{{nil, "в архиве"}, {store.ErrConflict, "не в архиве"}, {store.ErrNotFound, "не найдена"}, {store.ErrDatabase, "неизвестен"}} {
		d.previewErr, d.afterErr = nil, tc.err
		writes, previews := d.writes, d.previews
		body = post(500)
		if d.writes != writes+1 || d.previews != previews+2 || !strings.Contains(body, tc.text) || strings.Contains(body, `name="token"`) {
			t.Fatal("нужна проверка состояния без повтора POST", tc.text)
		}
	}
}

func TestFeedDeletionAccess(t *testing.T) {
	s, d := feedDeleteFixture(t)
	d.enabled = false
	if strings.Contains(coreResponse(t, s, coreRequest("GET", "/sources?state=retired", nil), 200).Body.String(), "Удалить навсегда") {
		t.Fatal("действие недоступно")
	}
	s.direct = d.directFeedSpy
	api := feedAPI(t, s)
	api("/feeds/7/delete", "", 403)
	api("/feeds/7/delete", "confirm=1&token=x", 403)
	s.direct, s.intake, d.enabled = d, nil, true
	if !strings.Contains(api("/bootstrap", "", 200), `"deleteFeed":false`) {
		t.Fatal("удаление в режиме чтения")
	}
	api("/feeds/7/delete", "", 403)
	api("/feeds/7/delete", "confirm=1&token=x", 403)
	if d.previews != 0 || d.writes != 0 {
		t.Fatal("доступ без прав")
	}
}

func TestFeedDeletePageRemovedLabel(t *testing.T) {
	for n, want := range map[int64]string{0: "находок", 1: "находка", 2: "находки", 11: "находок", 14: "находок", 21: "находка", 24: "находки", 25: "находок"} {
		p := feedDeletePage{FeedDeletion: store.FeedDeletion{Removed: n}}
		if got := p.RemovedLabel(); got != want {
			t.Errorf("%d %s, нужно %s", n, got, want)
		}
	}
}
