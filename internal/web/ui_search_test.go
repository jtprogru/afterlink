package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"testing"

	"github.com/jtprogru/afterlink/internal/search"
	"github.com/jtprogru/afterlink/internal/store"
)

func TestUISearchAndFragment(t *testing.T) {
	s, m, id := searchServer(t)
	get := func(path string, status int, screen, code string, data any) {
		t.Helper()
		w := coreResponse(t, s, coreRequest("GET", "/api/ui/v1/search"+path, nil), status)
		var reply struct {
			Screen string
			Data   json.RawMessage
			Error  *struct{ Code string }
		}
		if err := json.Unmarshal(w.Body.Bytes(), &reply); err != nil || reply.Screen != screen || (reply.Error != nil) != (status >= 400) || (reply.Error != nil && reply.Error.Code != code) {
			t.Fatal(path, err, w.Body.String())
		}
		for _, forbidden := range []string{"objects/", "PRIVATE", `"Start":`, `"End":`} {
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
	query := func(path string, status int, reply search.Results, err error) results {
		t.Helper()
		var r results
		m.expectFind(path, reply, err)
		get(path, status, "search", map[int]string{422: "invalid", 409: "conflict"}[status], &r)
		if r.Hits == nil || r.Paging.Total != nil {
			t.Fatal(r)
		}
		return r
	}
	if r := query("", 200, search.Results{}, search.ErrMissing); !r.Missing {
		t.Fatal(r)
	}
	for _, path := range []string{"?q=%22abc", "?q=abc&unknown=PRIVATE", "?q=abc&page=0", "?q=abc&size=100"} {
		if r := query(path, 422, search.Results{}, store.ErrInvalid); !r.Invalid || r.Query.Q == "" {
			t.Fatal(path, r)
		}
	}
	hit := search.Hit{ID: id, SnapshotID: 7, Title: "Заголовок"}
	if r := query("?q=Заголовок", 200, search.Results{Hits: []search.Hit{hit}}, nil); len(r.Hits) != 1 || r.Hits[0].BlockNo != nil || r.Hits[0].Excerpt == nil || len(r.Hits[0].Excerpt) != 0 {
		t.Fatal(r)
	}
	hit.BlockNo, hit.Section = 2, "Раздел"
	hit.Excerpt = []search.Segment{{Text: "свежесть данных", Mark: true}, {Text: " "}, {Text: "CI/CD", Mark: true}}
	generation := strings.Repeat("b", 64)
	path := "?size=10&q=" + url.QueryEscape(`"свежесть данных" CI/CD`)
	r := query(path, 200, search.Results{Coverage: search.Coverage{Generation: generation}, Page: 1, Size: 10, Hits: []search.Hit{hit}}, nil)
	if len(r.Hits) != 1 || r.Generation != generation || r.Version != search.MapVersion || r.Paging.Page != 1 || r.Paging.Size != 10 || r.Paging.HasNext {
		t.Fatal(r)
	}
	h := r.Hits[0]
	if h.ID != string(id) || h.SnapshotID != "7" || h.BlockNo == nil || *h.BlockNo != 2 || h.Section != "Раздел" || len(h.Excerpt) != 3 || !h.Excerpt[0].Mark || h.Excerpt[0].Text != "свежесть данных" || !h.Excerpt[2].Mark {
		t.Fatal(h)
	}
	if beyond := query(path+"&page=999&generation="+r.Generation, 200, search.Results{Page: 999, Size: 10}, nil); len(beyond.Hits) != 0 || beyond.Paging.HasNext || beyond.Changed {
		t.Fatal(beyond)
	}
	fragment := fmt.Sprintf("/%s/%s/blocks/%d?version=", h.ID, h.SnapshotID, *h.BlockNo)
	var e struct{ ID, SnapshotID, Section, Before, Text, After string }
	evidence := search.Evidence{ID: id, SnapshotID: hit.SnapshotID, Section: hit.Section, Before: "## Раздел", Text: "свежесть данных CI/CD", After: "После"}
	m.expectFragment(evidence, 2, search.MapVersion, nil)
	get(fragment+r.Version, 200, "fragment", "", &e)
	if e.ID != h.ID || e.SnapshotID != h.SnapshotID || e.Section != h.Section || e.Before != "## Раздел" || e.Text != "свежесть данных CI/CD" || e.After != "После" {
		t.Fatal(e)
	}
	evidence.Text = "PRIVATE"
	m.expectFragment(evidence, 999, search.MapVersion, store.ErrNotFound)
	get(fmt.Sprintf("/%s/%s/blocks/999?version=%s", h.ID, h.SnapshotID, r.Version), 404, "", "not_found", nil)
	m.expectFragment(evidence, 2, "old", search.ErrChanged)
	get(fragment+"old", 409, "", "fragment_changed", nil)
	m.expectFragment(evidence, 2, search.MapVersion, search.ErrChanged)
	get(fragment+r.Version, 409, "", "fragment_changed", nil)
	if stale := query(path+"&page=2&generation="+r.Generation, 409, search.Results{Changed: true}, nil); !stale.Changed || len(stale.Hits) != 0 {
		t.Fatal(stale)
	}
	if broken := query("?q=Новая", 200, search.Results{Skipped: true}, nil); !broken.Partial || len(broken.Hits) != 0 {
		t.Fatal(broken)
	}
	evidence.SnapshotID++
	m.expectFragment(evidence, 2, search.MapVersion, search.ErrFile)
	get(fmt.Sprintf("/%s/%d/blocks/2?version=%s", id, evidence.SnapshotID, r.Version), 409, "", "fragment_unverified", nil)
	m.expectFind(path, search.Results{}, errors.New("PRIVATE objects/"))
	get(path, 503, "", "search_unavailable", nil)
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
