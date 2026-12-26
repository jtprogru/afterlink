package web

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestUIBrowserSession(t *testing.T) {
	s, db := coreServer(t)
	const prefix = "/api/ui/v1/"
	bootstrap := func(old *http.Cookie) (*http.Cookie, string) {
		t.Helper()
		r := coreRequest("GET", prefix+"bootstrap", nil)
		if old != nil {
			r.AddCookie(old)
		}
		w := coreResponse(t, s, r, 200)
		var b struct {
			Version      int
			CSRF         string
			Capabilities map[string]bool
		}
		if json.Unmarshal(w.Body.Bytes(), &b) != nil || b.Version != 1 || len(b.CSRF) != 64 || !b.Capabilities["add"] || b.Capabilities["deleteArticle"] {
			t.Fatal("invalid bootstrap")
		}
		cookies := w.Result().Cookies()
		if old != nil {
			if len(cookies) != 0 {
				t.Fatal("rotated session")
			}
			return old, b.CSRF
		}
		if len(cookies) != 1 || !cookies[0].HttpOnly || cookies[0].Path != "/" || cookies[0].SameSite != http.SameSiteStrictMode {
			t.Fatal("invalid cookie")
		}
		return cookies[0], b.CSRF
	}
	c, token := bootstrap(nil)
	other, otherToken := bootstrap(nil)
	if _, again := bootstrap(c); again != token || token == otherToken {
		t.Fatal("session binding")
	}
	post := func() *http.Request {
		r := coreRequest("POST", prefix+"articles", strings.NewReader("url=https://habr.com/ru/articles/41/"))
		r.AddCookie(c)
		r.Header.Set("Origin", "http://"+coreHost)
		r.Header.Set("Sec-Fetch-Site", "same-origin")
		r.Header.Set("X-CSRF-Token", token)
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		return r
	}
	for _, key := range []string{"Origin", "Sec-Fetch-Site", "Cookie", "X-CSRF-Token"} {
		r := post()
		r.Header.Del(key)
		w := coreResponse(t, s, r, 403)
		if !json.Valid(w.Body.Bytes()) {
			t.Error(key, "non JSON rejection")
		}
	}
	r := post()
	r.Header.Del("Cookie")
	r.AddCookie(other)
	coreResponse(t, s, r, 403)
	r = post()
	r.Header.Set("Origin", "http://localhost:8123")
	coreResponse(t, s, r, 403)
	r = post()
	r.Header.Set("Sec-Fetch-Site", "cross-site")
	coreResponse(t, s, r, 403)
	r = post()
	r.Header.Add("X-CSRF-Token", token)
	coreResponse(t, s, r, 403)
	for _, path := range []string{"static/ui.js", "healthz", "api/v1/articles", "unknown"} {
		w := coreResponse(t, s, coreRequest("GET", prefix+path, nil), 404)
		if !json.Valid(w.Body.Bytes()) {
			t.Fatal(path)
		}
	}
	var count int
	check := func(table string, want int) {
		t.Helper()
		if err := db.DB.QueryRow("SELECT count(*) FROM " + table).Scan(&count); err != nil || count != want {
			t.Fatalf("%s: %v count=%d", table, err, count)
		}
	}
	check("articles", 0)
	for i := 0; i < 2; i++ {
		w := coreResponse(t, s, post(), 200)
		if w.Header().Get("Location") != "" || !strings.Contains(w.Body.String(), `"target":"/articles/`) || (i == 1) != strings.Contains(w.Body.String(), "Уже в библиотеке") {
			t.Fatal(w.Body.String())
		}
	}
	check("articles", 1)
	check("jobs", 0)
	s.secret[0] ^= 1
	coreResponse(t, s, post(), 403)
	if _, newToken := bootstrap(c); newToken == token {
		t.Fatal("expired token still valid")
	}
}
