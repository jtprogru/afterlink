//go:build slice

package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
	"github.com/jtprogru/afterlink/internal/web"
)

func testIntake(t *testing.T, ctx context.Context, l, second *Library) {
	t.Helper()
	const host = "127.0.0.1:31234"
	s, err := web.NewIntake(l, l, host)
	if err != nil {
		t.Fatal(err)
	}
	var cookie *http.Cookie
	request := func(path, kind, body string, status int) *httptest.ResponseRecorder {
		t.Helper()
		method := "POST"
		if path == "/" {
			method = "GET"
		}
		r := httptest.NewRequestWithContext(ctx, method, "http://"+host+path, strings.NewReader(body))
		r.RemoteAddr = "127.0.0.1:33333"
		if kind != "" {
			r.Header.Set("Content-Type", kind)
		}
		if cookie != nil && !strings.HasPrefix(path, "/api/") {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s: %d вместо %d", path, w.Code, status)
		}
		return w
	}
	index := request("/", "", "", 200)
	for _, c := range index.Result().Cookies() {
		if c.Name == "afterlink_session" {
			cookie = c
		}
	}
	match := regexp.MustCompile(`name="csrf" value="([a-f0-9]+)"`).FindStringSubmatch(index.Body.String())
	if cookie == nil || match == nil {
		t.Fatal("нет сессии формы")
	}
	csrf := match[1]
	post := func(path string, v url.Values, status int) *httptest.ResponseRecorder {
		t.Helper()
		v.Set("csrf", csrf)
		return request(path, "application/x-www-form-urlencoded", v.Encode(), status)
	}
	a, _ := source.Resolve("https://habr.com/ru/articles/99501/")
	b, _ := source.Resolve("https://habr.com/ru/articles/99502/")
	c, _ := source.Resolve("https://habr.com/ru/articles/99503/")
	var baselineJobs int
	if err := l.conn.QueryRow(ctx, `SELECT count(*) FROM jobs`).Scan(&baselineJobs); err != nil {
		t.Fatal(err)
	}
	start, err := l.Boundary(ctx)
	if err != nil {
		t.Fatal(err)
	}
	w := post("/articles", url.Values{"url": {a.URL}}, 303)
	if w.Header().Get("Location") != "/articles/"+string(a.ArticleID()) {
		t.Fatal("неверный адрес карточки")
	}
	if err := pollTestDiscoveries(t, ctx, second); err != nil {
		t.Fatal(err)
	}
	decision := func(addr source.Address, expected, action string, status int) {
		t.Helper()
		var id int64
		if err := l.conn.QueryRow(ctx, `SELECT discovery_id FROM discoveries WHERE identity=$1`, store.ArticleIdentity(addr)).Scan(&id); err != nil {
			t.Fatal(err)
		}
		post(fmt.Sprintf("/inbox/%d/%s", id, action), url.Values{"return": {"/inbox"}, "decision": {expected}}, status)
	}
	decision(b, "new", "skip", 303)
	decision(b, "new", "save", 409)
	decision(c, "new", "skip", 303)
	decision(c, "skipped", "restore", 303)
	decision(c, "new", "save", 303)
	decision(c, "new", "save", 303)
	decision(c, "new", "skip", 409)
	w = request("/api/v1/articles", "application/json", `["https://habr.com/ru/companies/example/articles/99501/?from=feed","`+b.URL+`","bad","`+b.URL+`","`+c.URL+`"]`, 200)
	var report struct {
		Added, Existing, Invalid int
		Results                  []struct{ ID source.ArticleID }
	}
	if err := json.Unmarshal(w.Body.Bytes(), &report); err != nil || report.Added != 1 || report.Existing != 3 || report.Invalid != 1 || len(report.Results) != 5 || report.Results[0].ID != a.ArticleID() || report.Results[3].ID != b.ArticleID() {
		t.Fatal("результат пакетного добавления", err)
	}
	decision(b, "skipped", "restore", 409)
	decision(b, "skipped", "save", 303)
	for i, addr := range []source.Address{a, c, b} {
		var seq int64
		var decision, origin string
		err := l.conn.QueryRow(ctx, `SELECT a.seq,a.origin,d.decision FROM articles a JOIN discoveries d ON d.article_id=a.id WHERE a.id=$1 AND d.identity=$2`, addr.ArticleID(), store.ArticleIdentity(addr)).Scan(&seq, &origin, &decision)
		if err != nil || seq != start+int64(i)+1 || origin != []string{"manual", "inbox", "manual"}[i] || decision != []string{"new", "saved", "skipped"}[i] {
			t.Fatalf("статья %d: seq=%d, %s/%s, %v", i, seq, origin, decision, err)
		}
		card, err := second.Card(ctx, addr.ArticleID())
		if err != nil || card.Busy || card.Status != "waiting" || card.Origin != origin || len(card.Subscriptions) != 2 || (card.Meta.Title != "") != (i == 1) {
			t.Fatal("данные карточки", i, err)
		}
	}
	var ok bool
	err = l.conn.QueryRow(ctx, `SELECT (SELECT count(*) FROM jobs)=$1 AND (SELECT max(seq) FROM articles)=$2`, baselineJobs, start+3).Scan(&ok)
	if err != nil || !ok {
		t.Fatal("задание или лишняя статья", err)
	}
	// Две вкладки могут одновременно использовать одну тестовую сессию PostgreSQL.
	codes := make(chan int, 2)
	for range 2 {
		go func() {
			r := httptest.NewRequestWithContext(ctx, "POST", "http://"+host+"/api/v1/articles", strings.NewReader(a.URL))
			r.RemoteAddr = "127.0.0.1:33333"
			r.Header.Set("Content-Type", "text/uri-list")
			w := httptest.NewRecorder()
			s.ServeHTTP(w, r)
			codes <- w.Code
		}()
	}
	if x, y := <-codes, <-codes; x != 200 || y != 200 {
		t.Fatal("одновременные запросы", x, y)
	}
	// Corruption of the second link must roll back both the new article and the first binding.
	if _, err = l.conn.Exec(ctx, `UPDATE discoveries SET url=$1 WHERE identity=$2`, a.URL, store.ArticleIdentity(b)); err != nil {
		t.Fatal(err)
	}
	d, _ := source.Resolve("https://habr.com/ru/articles/99504/")
	request("/api/v1/articles", "text/uri-list", d.URL+"\n"+b.URL, 409)
	if _, _, _, err := second.ArticleTarget(ctx, d.ArticleID()); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("частичный пакет", err)
	}
	if _, err = l.conn.Exec(ctx, `UPDATE discoveries SET url=$1 WHERE identity=$2`, b.URL, store.ArticleIdentity(b)); err != nil {
		t.Fatal(err)
	}
}
