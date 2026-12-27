package web

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/jtprogru/afterlink/internal/source"
)

func articleRequest(kind, body string) *http.Request {
	r := coreRequest("POST", "/api/v1/articles", strings.NewReader(body))
	r.Header.Set("Content-Type", kind)
	return r
}

func TestAddArticlesAPI(t *testing.T) {
	s, db := coreServer(t)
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
	report := post("text/uri-list; charset=UTF-8", list, 200)
	want := []articleResult{{2, "added", a.ArticleID()}, {4, "invalid", ""}, {5, "added", b.ArticleID()}, {6, "existing", a.ArticleID()}}
	if report.Added != 2 || report.Invalid != 1 || report.Existing != 1 || !slices.Equal(report.Results, want) {
		t.Fatal(report)
	}
	report = post("application/json", `["`+second+`","`+first+`"]`, 200)
	if report.Existing != 2 || report.Added != 0 || len(report.Results) != 2 || report.Results[0] != (articleResult{1, "existing", b.ArticleID()}) {
		t.Fatal(report)
	}
	report = post("application/json", `["https://unsupported.invalid/"]`, 422)
	if report.Invalid != 1 || len(report.Results) != 1 || report.Results[0].Status != "invalid" {
		t.Fatal(report)
	}
	var n int
	err = db.DB.QueryRow(`SELECT count(*) FROM articles WHERE status='waiting' AND origin='manual' AND NOT EXISTS(SELECT 1 FROM jobs)
		AND ((seq=1 AND url=?) OR (seq=2 AND url=?))`, first, second).Scan(&n)
	if err != nil || n != 2 {
		t.Fatal(n, err)
	}
}

func TestArticlesAPIAllowGeneric(t *testing.T) {
	const generic = "https://notes.example/posts/storage"
	const special = "https://habr.com/ru/articles/42/"
	const unsupported = "https://habr.com/ru/hubs/"
	for _, kind := range []string{"application/json", "text/uri-list"} {
		t.Run(kind, func(t *testing.T) {
			s, db := coreServer(t)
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
			if _, err := db.Writer.Exec(`INSERT INTO discoveries(identity,url,first_seen_at,last_seen_at) VALUES('url:'||?1,?1,1,1)`, generic); err != nil {
				t.Fatal(err)
			}
			if got := post(false, 200, generic, special, unsupported); got.Added != 1 || got.Invalid != 2 || got.Results[0] != (articleResult{1, "invalid", ""}) || got.Results[1].Status != "added" {
				t.Fatal(got)
			}
			var untouched bool
			if err := db.DB.QueryRow(`SELECT identity='url:'||url AND article_id IS NULL FROM discoveries`).Scan(&untouched); err != nil || !untouched {
				t.Fatal("без разрешения изменилась находка", err)
			}
			api := feedAPI(t, s)
			api("/inbox/1/save", "decision=new", 200)
			if got := post(false, 422, generic); got.Invalid != 1 || got.Results[0].ID != "" {
				t.Fatal(got)
			}
			got := post(true, 200, generic+"#backup", generic+"/", special, unsupported)
			if got.Added != 1 || got.Existing != 2 || got.Invalid != 1 || got.Results[0].Status != "existing" || got.Results[1].Status != "added" || got.Results[3].Status != "invalid" {
				t.Fatal(got)
			}
			if body := api("/articles", "url="+generic, 200); !strings.Contains(body, `/articles/`+string(got.Results[0].ID)) || !strings.Contains(body, "Уже в библиотеке") {
				t.Fatal(body)
			}
			var saved bool
			if err := db.DB.QueryRow(`SELECT article_id=? AND (SELECT count(*) FROM articles)=3 AND NOT EXISTS(SELECT 1 FROM jobs) FROM discoveries`, got.Results[0].ID).Scan(&saved); err != nil || !saved {
				t.Fatal("потеряна связь, дубль или задание", err)
			}
		})
	}
}

func TestArticlesAPIJSONLimit(t *testing.T) {
	s, _ := coreServer(t)
	const url = `"https://habr.com/ru/articles/42/"`
	list := `[` + strings.Repeat(url+`,`, 499) + url
	coreResponse(t, s, articleRequest("application/json", list+`,`+url+`]`), 413)
	w := coreResponse(t, s, articleRequest("application/json", list+`]`), 200)
	var report articleReport
	if err := json.Unmarshal(w.Body.Bytes(), &report); err != nil || report.Added != 1 || report.Existing != 499 {
		t.Fatalf("added=%d existing=%d: %v", report.Added, report.Existing, err)
	}
}

func TestArticlesAPIBoundary(t *testing.T) {
	s, db := coreServer(t)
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
	coreResponse(t, s, coreRequest("POST", "/articles", strings.NewReader(one)), 403)
	var n int
	if err := db.DB.QueryRow(`SELECT count(*) FROM articles`).Scan(&n); err != nil || n != 0 {
		t.Fatal(n, err)
	}
}
