package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/jtprogru/afterlink/internal/store"
)

type reactionSpy struct {
	localReader
	items              []store.Discovery
	enabled            bool
	filter             store.InboxFilter
	calls              int
	id                 int64
	expected, reaction string
	err                error
}

func (s *reactionSpy) ReactionsEnabled() bool { return s.enabled }

func (s *reactionSpy) Inbox(_ context.Context, f store.InboxFilter) (store.InboxPage, error) {
	s.filter = f
	return store.InboxPage{Reactions: s.enabled, Page: f.Page, More: true, Items: s.items}, nil
}

func (s *reactionSpy) SetReaction(_ context.Context, id int64, expected, reaction string) error {
	s.calls++
	s.id, s.expected, s.reaction = id, expected, reaction
	return s.err
}

func reactionFixture(t *testing.T, enabled, readOnly bool) (*Server, *reactionSpy) {
	t.Helper()
	_, db, id, _ := cardFixture(t)
	spy := &reactionSpy{localReader: localReader{db}, enabled: enabled, items: []store.Discovery{
		{ID: 1, ArticleID: id, Reaction: "like"},
		{ID: 2, Decision: "new", Supported: true, URL: "https://habr.com/ru/articles/43/"},
		{ID: 3, Decision: "skipped", Reaction: "dislike", URL: "https://news.example/3"},
	}}
	s, err := newServer(spy, coreHost)
	if err != nil {
		t.Fatal(err)
	}
	if !readOnly {
		s.intake = spy
	}
	if _, err := s.routes(); err != nil {
		t.Fatal(err)
	}
	return s, spy
}

const reactionInbox = "/inbox?state=all&subscription_id=9&page=2"

func TestUIInboxSaveHints(t *testing.T) {
	s, db := coreServer(t)
	const raw = "https://notes.example/posts/storage"
	_, err := db.Writer.Exec(`INSERT INTO sources(name,home_url) VALUES('Лента','https://feed.example/');
		INSERT INTO feeds(url) VALUES('https://feed.example/rss');
		INSERT INTO subscriptions(subscription_id,source_id,feed_id,state) VALUES(1,1,1,'active');
		INSERT INTO feed_keys VALUES(1,'guid:post','post'),(1,'guid:hub','hub');
		INSERT INTO discoveries(identity,url,title,first_seen_at,last_seen_at) VALUES('url:'||?1,?1,'Статья',1,1),('url:https://habr.com/ru/hubs/','https://habr.com/ru/hubs/','Хабы',1,1);
		INSERT INTO discovery_origins VALUES(1,1,1,'guid:post',1,1),(2,1,1,'guid:hub',1,1)`, raw)
	if err != nil {
		t.Fatal(err)
	}
	api := feedAPI(t, s)
	const warning = "Получится ли извлечь текст, узнаем при обработке. При включённом расписании ссылку может подобрать следующая партия."
	check := func(query, hint string, supported, local bool) {
		t.Helper()
		path := "/inbox?state=all&q=" + url.QueryEscape(query)
		var reply struct{ Data struct{ Items []uiFinding } }
		if err := json.Unmarshal([]byte(api(path, "", 200)), &reply); err != nil || len(reply.Data.Items) != 1 {
			t.Fatal(err, reply)
		}
		item := reply.Data.Items[0]
		if item.Supported != supported || item.Local != local || !strings.Contains(item.Hint, hint) {
			t.Fatal(item)
		}
		body := coreResponse(t, s, coreRequest("GET", path, nil), 200).Body.String()
		hasSave := strings.Contains(body, `action="/inbox/`+item.ID+`/save"`)
		if item.Site == "" || !strings.Contains(body, item.Site+"</span> · "+item.Hint) || hasSave != (supported && item.ArticleID == "") {
			t.Fatal("встроенный интерфейс и API расходятся", item)
		}
	}
	check("Статья", warning, true, false)
	check("Хабы", "не поддерживается", false, false)
	api("/inbox/2/save", "decision=new", 422)
	api("/inbox/1/save", "decision=new", 200)
	check("Статья", "Локальной копии нет", true, false)
	if _, err := db.Writer.Exec(`UPDATE articles SET status='html'`); err != nil {
		t.Fatal(err)
	}
	check("Статья", "Есть локальная копия", true, true)
}

func TestInboxReactionControls(t *testing.T) {
	s, spy := reactionFixture(t, true, false)
	cookie, csrf, _ := coreSession(t, s)
	body := processingGet(t, s, cookie, reactionInbox, "", 200).Body.String()
	for _, want := range []string{
		`<select id="reaction" name="reaction">`, `>Без отметки</option>`,
		`action="/inbox/1/reaction"`, `action="/inbox/2/reaction"`, `action="/inbox/3/reaction"`,
		`Отметка: Нравится`, `Отметка: Не нравится`, `name="expected" value="none"`, `name="expected" value="dislike"`,
		`value="like" aria-pressed="false">Нравится`, `value="dislike" aria-pressed="true">Не нравится`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("нет %q", want)
		}
	}
	if strings.Count(body, "Снять отметку") != 2 || strings.Contains(body, "/inbox/3/save") {
		t.Error("снимать можно только имеющиеся отметки, сохранять — только поддерживаемые ссылки")
	}
	for _, filter := range []string{"", "none", "dislike", "like"} {
		body = processingGet(t, s, cookie, reactionInbox+"&reaction="+filter, "", 200).Body.String()
		want := store.InboxFilter{State: "all", SubscriptionID: 9, Page: 2, Sort: "seen", Reaction: filter}
		if spy.filter != want || !strings.Contains(body, `value="`+filter+`" selected>`) {
			t.Errorf("не применён фильтр %q", filter)
		}
	}
	for _, page := range []string{"1", "3"} {
		if !strings.Contains(body, `href="/inbox?page=`+page+`&amp;reaction=like&amp;state=all&amp;subscription_id=9"`) {
			t.Error("потерян фильтр при переходе на страницу", page)
		}
	}
	_, after, _ := strings.Cut(body, `action="/inbox/1/reaction"`)
	form, _, _ := strings.Cut(after, `</form>`)
	for _, want := range []string{
		`method="post"`, `name="csrf" value="` + csrf + `"`, `name="expected" value="like"`,
		`name="return" value="/inbox?state=all&amp;subscription_id=9&amp;page=2&amp;reaction=like"`,
		`name="reaction" value="like" aria-pressed="true">Нравится`, `name="reaction" value="dislike" aria-pressed="false">Не нравится`,
		`name="reaction" value="none">Снять отметку`,
	} {
		if !strings.Contains(form, want) {
			t.Errorf("в форме нет %q", want)
		}
	}
	for _, invalid := range []string{"all", "Like", "like&reaction=none"} {
		processingGet(t, s, cookie, reactionInbox+"&reaction="+invalid, "", 422)
	}
	if spy.calls != 0 {
		t.Fatal("просмотр изменил отметку")
	}
}

func reactionRequest(cookie *http.Cookie, id, fields string) *http.Request {
	r := coreRequest("POST", "/inbox/"+id+"/reaction", strings.NewReader(fields))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.AddCookie(cookie)
	return r
}

func TestInboxReactionPost(t *testing.T) {
	s, spy := reactionFixture(t, true, false)
	cookie, csrf, _ := coreSession(t, s)
	post := func(id, fields string, status int) string {
		t.Helper()
		w := coreResponse(t, s, reactionRequest(cookie, id, "csrf="+csrf+"&"+fields), status)
		return w.Header().Get("Location")
	}
	const fields = "expected=none&reaction=like"
	coreResponse(t, s, coreRequest("GET", "/inbox/3/reaction", nil), 405)
	coreResponse(t, s, reactionRequest(cookie, "3", fields), 403)
	post("0", fields, 422)
	for _, bad := range []string{
		"reaction=like", "expected=none", "expected=&reaction=like", "expected=all&reaction=none", "expected=like&reaction=new",
		fields + "&decision=new", fields + "&reaction=none", fields + "&expected=like", fields + "&return=//example.org",
		fields + "&return=/catalog", fields + "&return=/inbox?reaction=bad",
	} {
		post("3", bad, 422)
	}
	if spy.calls != 0 {
		t.Fatal("некорректная форма дошла до записи")
	}
	target := reactionInbox + "&reaction=none"
	if got := post("3", fields+"&return="+url.QueryEscape(target), 303); got != target || spy.calls != 1 || spy.id != 3 || spy.expected != "none" || spy.reaction != "like" {
		t.Fatal("неверная отметка или адрес возврата", got)
	}
	if got := post("3", "expected=dislike&reaction=none", 303); got != "/inbox" || spy.expected != "dislike" || spy.reaction != "none" {
		t.Fatal("неверное снятие отметки", got)
	}
	for err, status := range map[error]int{store.ErrConflict: 409, store.ErrNotFound: 404, store.ErrInvalid: 422} {
		spy.err = err
		post("3", "expected=like&reaction=dislike", status)
	}
}

func TestInboxReactionPermissions(t *testing.T) {
	sqlite, _ := coreServer(t)
	disabled, _ := reactionFixture(t, false, false)
	for s, path := range map[*Server]string{sqlite: "/inbox?state=all", disabled: reactionInbox} {
		cookie, csrf, _ := coreSession(t, s)
		body := processingGet(t, s, cookie, path, "", 200).Body.String()
		if strings.Contains(body, `name="reaction"`) || strings.Contains(body, `Отметка:`) {
			t.Fatal("реакции без расширения")
		}
		processingGet(t, s, cookie, path+"&reaction=none", "", 422)
		coreResponse(t, s, reactionRequest(cookie, "1", "csrf="+csrf+"&expected=none&reaction=like"), 404)
	}
	ro, _ := reactionFixture(t, true, true)
	body := coreResponse(t, ro, coreRequest("GET", reactionInbox+"&reaction=like", nil), 200).Body.String()
	if !strings.Contains(body, `Отметка: Нравится`) || strings.Contains(body, `action="/inbox/`) {
		t.Fatal("в режиме чтения отметка должна быть видна без кнопок")
	}
	coreResponse(t, ro, coreRequest("POST", "/inbox/1/reaction", nil), 403)
}

func TestInboxOriginRemoved(t *testing.T) {
	s, spy := reactionFixture(t, true, true)
	api := feedAPI(t, s)
	spy.items[2].OriginRemoved = true
	const path = "/inbox?state=skipped&sort=source&page=2"
	body := coreResponse(t, s, coreRequest("GET", path, nil), 200).Body.String()
	if strings.Count(body, "Удалённая подписка") != 1 || strings.Contains(body, "Из лент:") || strings.Contains(body, "subscription_id=") {
		t.Fatal("пояснение вместо ссылки нужно только при явном флаге")
	}
	body = api(path, "", 200)
	if strings.Count(body, `"OriginRemoved":true`) != 1 || strings.Count(body, `"OriginRemoved":false`) != 2 || strings.Count(body, `"Feeds":[]`) != 3 {
		t.Fatal(body)
	}
	spy.items[2].OriginRemoved = false
	spy.items[2].Feeds = []store.DiscoveryOrigin{{LibrarySubscription: store.LibrarySubscription{ID: 8, Name: "Другая"}}}
	body = coreResponse(t, s, coreRequest("GET", path, nil), 200).Body.String()
	if strings.Contains(body, "Удалённая подписка") || !strings.Contains(body, "Другая · №8") {
		t.Fatal("вернувшееся происхождение не показано")
	}
}
