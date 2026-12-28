package web

import (
	"context"
	"html"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/jtprogru/afterlink/internal/article"
	"github.com/jtprogru/afterlink/internal/search"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

type searchSpy struct {
	emptyApp
	t        *testing.T
	query    url.Values
	results  search.Results
	evidence search.Evidence
	number   int
	version  string
	err      error
}

func searchServer(t *testing.T) (*Server, *searchSpy, source.ArticleID) {
	t.Helper()
	m := &searchSpy{t: t}
	t.Cleanup(m.checkCalls)
	return mockServer(t, m), m, source.ArticleID(strings.Repeat("a", 64))
}

func (m *searchSpy) checkCalls() {
	m.t.Helper()
	if m.query != nil || m.number != 0 {
		m.t.Error("пропущен Find или Fragment", m.query, m.number)
	}
}

func (m *searchSpy) expectFind(path string, results search.Results, err error) {
	m.t.Helper()
	m.checkCalls()
	u, parseErr := url.Parse(path)
	if parseErr != nil {
		m.t.Fatal(parseErr)
	}
	m.query, m.results, m.err = u.Query(), results, err
}

func (m *searchSpy) expectFragment(e search.Evidence, number int, version string, err error) {
	m.t.Helper()
	m.checkCalls()
	m.evidence, m.number, m.version, m.err = e, number, version, err
}

func (m *searchSpy) Find(_ context.Context, query url.Values) (search.Results, error) {
	m.t.Helper()
	if m.query == nil || query.Encode() != m.query.Encode() {
		m.t.Fatalf("неожиданный Find(%v), ожидалось %v", query, m.query)
	}
	m.query = nil
	return m.results, m.err
}

func (m *searchSpy) Fragment(_ context.Context, id source.ArticleID, snapshot int64, number int, version string) (search.Evidence, error) {
	m.t.Helper()
	if m.number == 0 || id != m.evidence.ID || snapshot != m.evidence.SnapshotID || number != m.number || version != m.version {
		m.t.Fatal("неожиданный Fragment", id, snapshot, number, version)
	}
	m.number = 0
	return m.evidence, m.err
}

func TestSearchPages(t *testing.T) {
	s, m, id := searchServer(t)
	get := func(path string, status int) string {
		t.Helper()
		return coreResponse(t, s, coreRequest("GET", path, nil), status).Body.String()
	}
	m.expectFind("/search", search.Results{}, search.ErrMissing)
	if body := get("/search", 503); !strings.Contains(body, "не удалось прочитать индекс") || strings.Contains(body, "data-live") {
		t.Fatal(body)
	}
	m.expectFind("/search", search.Results{Empty: true}, nil)
	if body := get("/search", 200); !strings.Contains(body, "пока нет пригодных текстов") || strings.Contains(body, "data-live") {
		t.Fatal(body)
	}
	for _, path := range []string{"/search?q=%22", "/search?q=foo&page=0", "/search?sort=bad", "/search?published_to=2024-02-31"} {
		m.expectFind(path, search.Results{}, store.ErrInvalid)
		if body := get(path, 422); !strings.Contains(body, `name="q"`) {
			t.Fatal(body)
		}
	}
	get("/search?back=//other", 422)
	doc := store.SearchDocument{ID: id, SnapshotID: 7, Title: "<script>Когда API отвечает</script>"}
	const markdown = "# Пример\n\n[Оригинал](https://example.org/)\n\nСложность: неизвестна" + article.HeaderBoundary +
		"## Проверка результата\n\nсвежесть данных error\\_budget &lt;img src=x&gt;"
	find := func(q string) string {
		t.Helper()
		hit, ok, err := search.VerifyEvidence(t.Context(), q, doc, markdown)
		if err != nil || !ok {
			t.Fatal(q, err)
		}
		path := "/search?q=" + url.QueryEscape(q) + "&size=10"
		m.expectFind(path, search.Results{Coverage: search.Coverage{Documents: 1}, Page: 1, Size: 10, Hits: []search.Hit{hit}}, nil)
		return get(path, 200)
	}
	if body := find("error_budget"); !strings.Contains(body, "<mark>error_budget</mark>") {
		t.Fatal("GFM escapes in technical literal")
	}
	const phrase = `"свежесть данных"`
	body := find(phrase)
	for _, text := range []string{"<mark>свежесть данных</mark>", "Проверка результата", string(id) + "/read?snapshot_id=7", "Карточка", "Проверить фрагмент"} {
		if !strings.Contains(body, text) {
			t.Fatal(text, body)
		}
	}
	if strings.Contains(body, "<script>") || strings.Contains(body, "<img src=x>") || strings.Contains(body, "objects/") {
		t.Fatal(body)
	}
	fragmentLink := func(body string) string {
		t.Helper()
		link := regexp.MustCompile(`href="(/search/[^" ]+/blocks/[^" ]+)"`).FindStringSubmatch(body)
		if len(link) != 2 {
			t.Fatal(body)
		}
		return html.UnescapeString(link[1])
	}
	fragment := fragmentLink(body)
	e := search.Evidence{ID: id, SnapshotID: doc.SnapshotID, Text: "свежесть данных error\\_budget"}
	m.expectFragment(e, 2, search.MapVersion, nil)
	body = get(fragment, 200)
	if !strings.Contains(body, "свежесть данных") || !strings.Contains(body, "К результатам") || !strings.Contains(body, `id="theme"`) {
		t.Fatal(body)
	}
	m.expectFragment(e, 999, search.MapVersion, store.ErrNotFound)
	get(strings.Replace(fragment, "/blocks/2?", "/blocks/999?", 1), 404)
	m.expectFragment(e, 2, "old", search.ErrChanged)
	get(strings.Replace(fragment, "version="+search.MapVersion, "version=old", 1), 409)
	m.expectFragment(e, 2, search.MapVersion, search.ErrChanged)
	get(fragment, 409)
	doc.SnapshotID++
	e.SnapshotID = doc.SnapshotID
	fragment = fragmentLink(find(phrase))
	m.expectFragment(e, 2, search.MapVersion, search.ErrFile)
	get(fragment, 409)
	query := "/search?q=" + url.QueryEscape(phrase) + "&size=10"
	m.expectFind(query, search.Results{Skipped: true}, nil)
	if body = get(query, 200); strings.Contains(body, "<mark>") || !strings.Contains(body, "пропущен") {
		t.Fatal(body)
	}
	m.expectFragment(e, 2, search.MapVersion, search.ErrMissing)
	get(fragment, 503)
}
