//go:build slice

package web

import (
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jtprogru/afterlink/internal/httpclient"
	"github.com/jtprogru/afterlink/internal/search"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
	"github.com/jtprogru/afterlink/internal/worker"
	"golang.org/x/sys/unix"
)

func legacyCardFixture(t *testing.T) (*Server, *store.Store, source.ArticleID, string) {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir = filepath.Join(dir, "library")
	if err = store.Init(t.Context(), dir); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(t.Context(), dir, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeTestResource(t, db) })
	h, err := New(db, &httpclient.Client{Store: db, Policy: httpclient.DefaultPolicy()}, coreHost)
	if err != nil {
		t.Fatal(err)
	}
	a, err := source.Resolve(cardURL)
	if err != nil {
		t.Fatal(err)
	}
	id, _, err := db.AddArticle(t.Context(), a, 1)
	if err != nil {
		t.Fatal(err)
	}
	return h.(*Server), db, id, "/articles/" + string(id)
}

// До удаления локального индекса: go test -tags=slice ./internal/web -run '^(TestLegacyMissingIndex|TestIndexFailureDoesNotFailPublication)$'
func TestLegacyMissingIndex(t *testing.T) {
	s, db, _, _ := legacyCardFixture(t)
	for _, path := range []string{"/search", uiPrefix + "/search"} {
		body := coreResponse(t, s, coreRequest("GET", path, nil), 200).Body.String()
		if path == "/search" && (!strings.Contains(body, "ещё не построен") || strings.Contains(body, "data-live")) {
			t.Fatal(body)
		}
		if _, err := os.Lstat(filepath.Join(db.Dir, "search.sqlite3")); !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
}

func TestIndexFailureDoesNotFailPublication(t *testing.T) {
	s, db, id, path := legacyCardFixture(t)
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
