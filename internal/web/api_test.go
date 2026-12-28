package web

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

func articleRequest(kind, body string) *http.Request {
	r := coreRequest("POST", "/api/v1/articles", strings.NewReader(body))
	r.Header.Set("Content-Type", kind)
	return r
}

type discoveryDecision struct {
	id               int64
	expected, action string
	err              error
}

type intakeSpy struct {
	t         *testing.T
	want      []source.Address
	reply     []store.ArticleAddition
	err       error
	decisions []discoveryDecision
}

func (m *intakeSpy) expect(addresses []source.Address, inserted ...bool) {
	m.t.Helper()
	if m.want != nil || len(addresses) != len(inserted) {
		m.t.Fatal("неверная последовательность вызовов AddArticles")
	}
	m.want = addresses
	m.reply = make([]store.ArticleAddition, len(addresses))
	for i, a := range addresses {
		m.reply[i] = store.ArticleAddition{ID: a.ArticleID(), Inserted: inserted[i]}
	}
}

func (m *intakeSpy) AddArticles(_ context.Context, got []source.Address, _ int64) ([]store.ArticleAddition, error) {
	m.t.Helper()
	if m.want == nil || !slices.Equal(got, m.want) {
		m.t.Fatalf("неожиданный AddArticles: %v, ожидалось %v", got, m.want)
	}
	m.want = nil
	return m.reply, m.err
}

func (m *intakeSpy) DecideDiscovery(_ context.Context, id int64, expected, action string, _ int64) error {
	m.t.Helper()
	if len(m.decisions) == 0 || id != m.decisions[0].id || expected != m.decisions[0].expected || action != m.decisions[0].action {
		m.t.Fatal("неожиданная запись находки", id, expected, action)
	}
	err := m.decisions[0].err
	m.decisions = m.decisions[1:]
	return err
}

func intakeServer(t *testing.T) (*Server, *intakeSpy) {
	t.Helper()
	s, err := newServer(&catalogReader{}, coreHost)
	if err != nil {
		t.Fatal(err)
	}
	m := &intakeSpy{t: t}
	t.Cleanup(func() {
		if m.want != nil || len(m.decisions) != 0 {
			t.Error("пропущена запись")
		}
	})
	s.intake = m
	if _, err := s.routes(); err != nil {
		t.Fatal(err)
	}
	return s, m
}

func TestArticlesAPIWriteFailure(t *testing.T) {
	s, m := intakeServer(t)
	a, err := source.Resolve("https://habr.com/ru/articles/42/")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		err    error
		status int
	}{{store.ErrConflict, 409}, {store.ErrDatabase, 500}} {
		m.expect([]source.Address{a}, false)
		m.err = tc.err
		w := coreResponse(t, s, articleRequest("text/uri-list", a.URL), tc.status)
		if !json.Valid(w.Body.Bytes()) || strings.Contains(w.Body.String(), a.URL) || strings.Contains(w.Body.String(), `"results"`) {
			t.Fatal("ответ при отказе записи", w.Body.String())
		}
	}
}

func TestAddArticlesAPI(t *testing.T) {
	s, m := intakeServer(t)
	post := func(kind, body string, status int) articleReport {
		t.Helper()
		w := coreResponse(t, s, articleRequest(kind, body), status)
		if w.Header().Get("Content-Type") != "application/json" || w.Header().Get("Set-Cookie") != "" {
			t.Fatal(w.Header())
		}
		var report articleReport
		if err := json.Unmarshal(w.Body.Bytes(), &report); err != nil {
			t.Fatal(err)
		}
		return report
	}
	const first = "https://habr.com/ru/articles/42/"
	const second = "https://medium.com/p/a1b2c3d4e5f6"
	a, err := source.Resolve(first)
	if err != nil {
		t.Fatal(err)
	}
	b, err := source.Resolve(second)
	if err != nil {
		t.Fatal(err)
	}
	list := "# links\r\n" + first + "\r\n\r\nhttp://localhost/private\n" + second + "\nhttps://habr.com/en/articles/00042?x=1"
	alias := a
	alias.URL = "https://habr.com/en/articles/42/"
	m.expect([]source.Address{a, b, alias}, true, true, false)
	report := post("text/uri-list; charset=UTF-8", list, 200)
	want := []articleResult{{2, "added", a.ArticleID()}, {4, "invalid", ""}, {5, "added", b.ArticleID()}, {6, "existing", a.ArticleID()}}
	if report.Added != 2 || report.Invalid != 1 || report.Existing != 1 || !slices.Equal(report.Results, want) {
		t.Fatal(report)
	}
	m.expect([]source.Address{b, a}, false, false)
	report = post("application/json", `["`+second+`","`+first+`"]`, 200)
	if report.Existing != 2 || report.Added != 0 || len(report.Results) != 2 || report.Results[0] != (articleResult{1, "existing", b.ArticleID()}) {
		t.Fatal(report)
	}
	report = post("application/json", `["https://unsupported.invalid/"]`, 422)
	if report.Invalid != 1 || len(report.Results) != 1 || report.Results[0].Status != "invalid" {
		t.Fatal(report)
	}
}

func TestArticlesAPIAllowGeneric(t *testing.T) {
	const generic = "https://notes.example/posts/storage"
	const special = "https://habr.com/ru/articles/42/"
	const unsupported = "https://habr.com/ru/hubs/"
	for _, kind := range []string{"application/json", "text/uri-list"} {
		t.Run(kind, func(t *testing.T) {
			s, m := intakeServer(t)
			post := func(allow bool, status int, urls ...string) articleReport {
				t.Helper()
				body := strings.Join(urls, "\n")
				if kind == "application/json" {
					data, err := json.Marshal(urls)
					if err != nil {
						t.Fatal(err)
					}
					body = string(data)
				}
				r := articleRequest(kind, body)
				if allow {
					r.Header.Set("Afterlink-Allow-Generic", "1")
				}
				w := coreResponse(t, s, r, status)
				var report articleReport
				if err := json.Unmarshal(w.Body.Bytes(), &report); err != nil || len(report.Results) != len(urls) {
					t.Fatal(err, report)
				}
				return report
			}
			resolve := func(raw string) source.Address {
				t.Helper()
				a, err := source.Resolve(raw)
				if err != nil {
					t.Fatal(err)
				}
				return a
			}
			a, b := resolve(generic), resolve(special)
			m.expect([]source.Address{b}, true)
			if got := post(false, 200, generic, special, unsupported); got.Added != 1 || got.Invalid != 2 || got.Results[0] != (articleResult{1, "invalid", ""}) || got.Results[1].Status != "added" {
				t.Fatal(got)
			}
			api := feedAPI(t, s)
			m.decisions = []discoveryDecision{{1, "new", "save", nil}}
			api("/inbox/1/save", "decision=new", 200)
			if got := post(false, 422, generic); got.Invalid != 1 || got.Results[0].ID != "" {
				t.Fatal(got)
			}
			m.expect([]source.Address{a, resolve(generic + "/"), b}, false, true, false)
			got := post(true, 200, generic+"#backup", generic+"/", special, unsupported)
			if got.Added != 1 || got.Existing != 2 || got.Invalid != 1 || got.Results[0].Status != "existing" || got.Results[1].Status != "added" || got.Results[3].Status != "invalid" {
				t.Fatal(got)
			}
			m.expect([]source.Address{a}, false)
			if body := api("/articles", "url="+generic, 200); !strings.Contains(body, `/articles/`+string(got.Results[0].ID)) || !strings.Contains(body, "Уже в библиотеке") {
				t.Fatal(body)
			}
		})
	}
}

func TestArticlesAPIJSONLimit(t *testing.T) {
	s, m := intakeServer(t)
	const url = `"https://habr.com/ru/articles/42/"`
	list := `[` + strings.Repeat(url+`,`, 499) + url
	coreResponse(t, s, articleRequest("application/json", list+`,`+url+`]`), 413)
	a, err := source.Resolve(strings.Trim(url, `"`))
	if err != nil {
		t.Fatal(err)
	}
	inserted := make([]bool, 500)
	inserted[0] = true
	m.expect(slices.Repeat([]source.Address{a}, 500), inserted...)
	w := coreResponse(t, s, articleRequest("application/json", list+`]`), 200)
	var report articleReport
	if err := json.Unmarshal(w.Body.Bytes(), &report); err != nil || report.Added != 1 || report.Existing != 499 {
		t.Fatalf("added=%d existing=%d: %v", report.Added, report.Existing, err)
	}
}

func TestArticlesAPIBoundary(t *testing.T) {
	s, _ := intakeServer(t)
	const one = `["https://habr.com/ru/articles/42/"]`
	for _, tc := range []struct {
		name   string
		change func(*http.Request)
		status int
	}{
		{"wrong host", func(r *http.Request) { r.Host = "localhost:8123" }, 400},
		{"remote", func(r *http.Request) { r.RemoteAddr = "192.0.2.1:80" }, 403},
		{"foreign origin", func(r *http.Request) { r.Header.Set("Origin", "https://elsewhere.invalid") }, 403},
		{"browser", func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "same-origin") }, 403},
		{"get", func(r *http.Request) { r.Method = "GET" }, 405},
		{"query", func(r *http.Request) { r.URL.RawQuery = "csrf=test" }, 400},
		{"form", func(r *http.Request) { r.Header.Set("Content-Type", "application/x-www-form-urlencoded") }, 415},
		{"plain", func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") }, 415},
		{"duplicate type", func(r *http.Request) { r.Header.Add("Content-Type", "text/plain") }, 415},
		{"empty generic", func(r *http.Request) { r.Header.Set("Afterlink-Allow-Generic", "") }, 400},
		{"wrong generic", func(r *http.Request) { r.Header.Set("Afterlink-Allow-Generic", "true") }, 400},
		{"combined generic", func(r *http.Request) { r.Header.Set("Afterlink-Allow-Generic", "1, 1") }, 400},
		{"duplicate generic", func(r *http.Request) {
			r.Header.Add("Afterlink-Allow-Generic", "1")
			r.Header.Add("afterlink-allow-generic", "1")
		}, 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := articleRequest("application/json", one)
			tc.change(r)
			w := coreResponse(t, s, r, tc.status)
			if !json.Valid(w.Body.Bytes()) || strings.Contains(w.Body.String(), "habr.com") {
				t.Fatal(w.Body.String())
			}
		})
	}
	for _, body := range []string{"", `[]`, `null`, `[null]`, `{"url":"test"}`, one + one, one[:len(one)-1] + `,42]`, "\xff"} {
		coreResponse(t, s, articleRequest("application/json", body), 400)
	}
	coreResponse(t, s, articleRequest("text/uri-list", "# comment\n\n"), 400)
	coreResponse(t, s, articleRequest("text/uri-list", strings.Repeat("https://habr.com/ru/articles/42/\n", 501)), 413)
	big := articleRequest("application/json", one+strings.Repeat(" ", 1<<20))
	big.ContentLength = -1
	coreResponse(t, s, big, 413)
	status := http.StatusForbidden
	if apiOnly {
		status = http.StatusNotFound
	}
	coreResponse(t, s, coreRequest("POST", "/articles", strings.NewReader(one)), status)
}
