package web

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jtprogru/afterlink/internal/archive"
	"github.com/jtprogru/afterlink/internal/search"
	"github.com/jtprogru/afterlink/internal/store"
	"github.com/jtprogru/afterlink/internal/worker"
)

func TestUISearchAndFragment(t *testing.T) {
	s, db, id, _ := cardFixture(t)
	ctx := t.Context()
	get := func(path string, status int, screen string, data any) {
		t.Helper()
		w := coreResponse(t, s, coreRequest("GET", "/api/ui/v1/search"+path, nil), status)
		var reply struct {
			Screen string
			Data   json.RawMessage
			Error  *struct{ Code string }
		}
		if err := json.Unmarshal(w.Body.Bytes(), &reply); err != nil || reply.Screen != screen || (reply.Error != nil) != (status >= 400) {
			t.Fatal(path, err, w.Body.String())
		}
		for _, forbidden := range []string{db.Dir, "objects/", "PRIVATE", `"Start":`, `"End":`} {
			if strings.Contains(w.Body.String(), forbidden) {
				t.Fatalf("лишние данные в ответе: %q", forbidden)
			}
		}
		if data == nil {
			if len(reply.Data) != 0 && string(reply.Data) != "null" {
				t.Fatal("вернули цитату при ошибке")
			}
		} else if err := json.Unmarshal(reply.Data, data); err != nil {
			t.Fatal(err)
		}
	}
	type results struct {
		Query                              struct{ Q string }
		Version, Generation                string
		Invalid, Missing, Changed, Partial bool
		Paging                             struct {
			Page, Size int
			HasNext    bool
			Total      *int
		}
		Hits []struct {
			ID, SnapshotID, Section string
			BlockNo                 *int
			Excerpt                 []struct {
				Text string
				Mark bool
			}
		}
	}
	query := func(path string, status int) results {
		t.Helper()
		var r results
		get(path, status, "search", &r)
		if r.Hits == nil || r.Paging.Total != nil {
			t.Fatal(r)
		}
		return r
	}
	if r := query("", 200); !r.Missing {
		t.Fatal(r)
	}
	if _, err := os.Stat(filepath.Join(db.Dir, "search.sqlite3")); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	for _, path := range []string{"?q=%22abc", "?q=abc&unknown=PRIVATE", "?q=abc&page=0", "?q=abc&size=100"} {
		if r := query(path, 422); !r.Invalid || r.Query.Q == "" {
			t.Fatal(path, r)
		}
	}
	publish := func(text string) {
		t.Helper()
		raw := `<article data-article-id="42"><h1>Заголовок</h1><div id="post-content-body"><h2>Раздел</h2><p>` + text + `</p><p>После</p></div></article>`
		h, err := archive.Put(ctx, db.Dir, id, "html", "manual", []byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		if err = db.EnqueueBrowser(ctx, h, 1); err != nil {
			t.Fatal(err)
		}
		if _, err = worker.New(db, s.client).Once(ctx); err != nil {
			t.Fatal(err)
		}
	}
	publish("свежесть данных CI/CD")
	if _, err := search.Rebuild(ctx, db); err != nil {
		t.Fatal(err)
	}
	if r := query("?q=Заголовок", 200); len(r.Hits) != 1 || r.Hits[0].BlockNo != nil || r.Hits[0].Excerpt == nil || len(r.Hits[0].Excerpt) != 0 {
		t.Fatal(r)
	}
	path := "?size=10&q=" + url.QueryEscape(`"свежесть данных" CI/CD`)
	r := query(path, 200)
	if len(r.Hits) != 1 || len(r.Generation) != 64 || r.Version != search.MapVersion || r.Paging.Page != 1 || r.Paging.Size != 10 || r.Paging.HasNext {
		t.Fatal(r)
	}
	h := r.Hits[0]
	if h.ID != string(id) || h.SnapshotID == "" || h.BlockNo == nil || h.Section != "Раздел" || len(h.Excerpt) != 3 || !h.Excerpt[0].Mark || h.Excerpt[0].Text != "свежесть данных" || !h.Excerpt[2].Mark {
		t.Fatal(h)
	}
	if beyond := query(path+"&page=999&generation="+r.Generation, 200); len(beyond.Hits) != 0 || beyond.Paging.HasNext || beyond.Changed {
		t.Fatal(beyond)
	}
	fragment := fmt.Sprintf("/%s/%s/blocks/%d?version=", h.ID, h.SnapshotID, *h.BlockNo)
	var e struct{ ID, SnapshotID, Section, Before, Text, After string }
	get(fragment+r.Version, 200, "fragment", &e)
	if e.ID != h.ID || e.SnapshotID != h.SnapshotID || e.Section != h.Section || e.Before != "## Раздел" || e.Text != "свежесть данных CI/CD" || e.After != "После" {
		t.Fatal(e)
	}
	get(fmt.Sprintf("/%s/%s/blocks/999?version=%s", h.ID, h.SnapshotID, r.Version), 404, "", nil)
	get(fragment+"old", 409, "", nil)
	publish("Новая цитата")
	get(fragment+r.Version, 409, "", nil)
	if stale := query(path+"&page=2&generation="+r.Generation, 409); !stale.Changed || len(stale.Hits) != 0 {
		t.Fatal(stale)
	}
	sn, err := store.GetSnapshot(ctx, db.DB, id, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(db.Dir, sn.MD.Key), []byte("PRIVATE"), 0600); err != nil {
		t.Fatal(err)
	}
	if broken := query("?q=Новая", 200); !broken.Partial || len(broken.Hits) != 0 {
		t.Fatal(broken)
	}
	get(fmt.Sprintf("/%s/%d/blocks/2?version=%s", id, sn.ID, r.Version), 409, "", nil)
	s.reader = unavailableReader{s.reader}
	get(path, 503, "", nil)
}

func TestUISearchMetadata(t *testing.T) {
	const n = 9007199254740993
	subs := []store.LibrarySubscription{{ID: n, Name: "Лента"}}
	page := searchPage{Results: search.Results{
		Page: 2, Size: 10, Incomplete: true, Subscriptions: subs,
		Hits: []search.Hit{{Seq: n, SnapshotID: n, PublishedAt: "2020-05-01T01:00:00+09:00", URL: "javascript:PRIVATE", Subscriptions: subs}, {Title: "Второй"}},
	}}
	view, err := new(Server).uiSearch(coreRequest("GET", "/search", nil), "search", page)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(view)
	if err != nil || strings.Contains(string(b), "PRIVATE") || strings.Count(string(b), `"ID":"9007199254740993"`) != 2 {
		t.Fatal(err, string(b))
	}
	for _, part := range []string{`"SnapshotID":"9007199254740993"`, `"Title":"Статья №9007199254740993"`, `"Title":"Второй"`, `"Published":"2020-05-01"`, `"Published":null`, `"Incomplete":true`, `"Subscriptions":[]`} {
		if !strings.Contains(string(b), part) {
			t.Fatal(part, string(b))
		}
	}
}
