package web

import (
	"html"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/jtprogru/afterlink/internal/search"
	"github.com/jtprogru/afterlink/internal/store"
	"github.com/jtprogru/afterlink/internal/worker"
	"golang.org/x/sys/unix"
)

func TestSearchPages(t *testing.T) {
	s, db, id, path := cardFixture(t)
	ctx := t.Context()
	get := func(path string, status int) string {
		t.Helper()
		return coreResponse(t, s, coreRequest("GET", path, nil), status).Body.String()
	}
	if body := get("/search", 200); !strings.Contains(body, "ещё не построен") || strings.Contains(body, "data-live") {
		t.Fatal(body)
	}
	if _, err := os.Lstat(filepath.Join(db.Dir, "search.sqlite3")); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	for _, path := range []string{"/search?q=%22", "/search?q=foo&page=0", "/search?sort=bad", "/search?published_to=2024-02-31"} {
		if body := get(path, 422); !strings.Contains(body, `name="q"`) {
			t.Fatal(body)
		}
	}
	get("/search?back=//other", 422)
	cookie, token, _ := coreSession(t, s)
	publish := func() {
		t.Helper()
		raw := `<article data-article-id="42"><h1>&lt;script&gt;Когда API отвечает&lt;/script&gt;</h1><div id="post-content-body"><h2>Проверка результата</h2><p>свежесть данных error_budget &lt;img src=x&gt;</p></div></article>`
		coreResponse(t, s, cardUpload(t, path, cookie, token, raw, ""), 303)
		if _, err := worker.New(db, s.client).Once(ctx); err != nil {
			t.Fatal(err)
		}
	}
	publish()
	if _, err := search.Rebuild(ctx, db); err != nil {
		t.Fatal(err)
	}
	if body := get("/search?q=error_budget", 200); !strings.Contains(body, "<mark>error_budget</mark>") {
		t.Fatal("GFM escapes in technical literal")
	}
	query := "/search?q=" + url.QueryEscape(`"свежесть данных"`) + "&size=10"
	body := get(query, 200)
	for _, text := range []string{"<mark>свежесть данных</mark>", "Проверка результата", string(id) + "/read?snapshot_id=", "Карточка", "Проверить фрагмент"} {
		if !strings.Contains(body, text) {
			t.Fatal(text, body)
		}
	}
	if strings.Contains(body, "<script>") || strings.Contains(body, "<img src=x>") || strings.Contains(body, "objects/") {
		t.Fatal(body)
	}
	link := regexp.MustCompile(`href="(/search/[^" ]+/blocks/[^" ]+)"`).FindStringSubmatch(body)
	if len(link) != 2 {
		t.Fatal(body)
	}
	fragment := html.UnescapeString(link[1])
	body = get(fragment, 200)
	if !strings.Contains(body, "свежесть данных") || !strings.Contains(body, "К результатам") || !strings.Contains(body, `id="theme"`) {
		t.Fatal(body)
	}
	get(strings.Replace(fragment, "/blocks/2?", "/blocks/999?", 1), 404)
	get(strings.Replace(fragment, "version=1", "version=2", 1), 409)
	publish()
	get(fragment, 409)
	current, err := store.GetSnapshot(ctx, db.DB, id, 0)
	if err != nil {
		t.Fatal(err)
	}
	body = get(query, 200)
	link = regexp.MustCompile(`href="(/search/[^" ]+/blocks/[^" ]+)"`).FindStringSubmatch(body)
	if len(link) != 2 {
		t.Fatal(body)
	}
	fragment = html.UnescapeString(link[1])
	if err = os.WriteFile(filepath.Join(db.Dir, current.MD.Key), []byte("broken"), 0600); err != nil {
		t.Fatal(err)
	}
	get(fragment, 409)
	if body = get(query, 200); strings.Contains(body, "<mark>") || !strings.Contains(body, "пропущен") {
		t.Fatal(body)
	}
	if err = os.Remove(filepath.Join(db.Dir, "search.sqlite3")); err != nil {
		t.Fatal(err)
	}
	get(fragment, 503)
}

func TestIndexFailureDoesNotFailPublication(t *testing.T) {
	s, db, id, path := cardFixture(t)
	ctx := t.Context()
	cookie, token, _ := coreSession(t, s)
	if _, err := search.Rebuild(ctx, db); err != nil {
		t.Fatal(err)
	}
	lock, err := os.Open(filepath.Join(db.Dir, "search.writer.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer closeTestResource(t, lock)
	if err = unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	raw := `<article data-article-id="42"><h1>Проверка</h1><div id="post-content-body"><p>новая версия</p></div></article>`
	coreResponse(t, s, cardUpload(t, path, cookie, token, raw, ""), 303)
	if _, err = worker.New(db, s.client).Once(ctx); err != nil {
		t.Fatal(err)
	}
	card, err := db.Card(ctx, id)
	if err != nil || card.Current.MD.ID == 0 || card.Latest.State != "succeeded" || card.Latest.Attempts != 0 {
		t.Fatal(card.Latest, err)
	}
	if err = unix.Flock(int(lock.Fd()), unix.LOCK_UN); err != nil {
		t.Fatal(err)
	}
	v := url.Values{"q": {"версия"}}
	before, err := search.Find(ctx, db, v)
	if err != nil || len(before.Hits) != 0 {
		t.Fatal(before, err)
	}
	if _, err = search.Update(ctx, db); err != nil {
		t.Fatal(err)
	}
	after, err := search.Find(ctx, db, v)
	if err != nil || len(after.Hits) != 1 || after.Hits[0].SnapshotID != card.Current.ID {
		t.Fatal(after, err)
	}
}
