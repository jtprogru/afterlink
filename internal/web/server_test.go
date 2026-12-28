package web

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/jtprogru/afterlink/internal/httpclient"
	"github.com/jtprogru/afterlink/internal/search"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

const coreHost = "127.0.0.1:8123"

func closeTestResource(t *testing.T, c io.Closer) {
	t.Helper()
	if err := c.Close(); err != nil {
		t.Error(err)
	}
}

type emptyApp struct {
	AppStore
	healthErr error
}

func (a *emptyApp) Health(context.Context) error                 { return a.healthErr }
func (*emptyApp) Library(context.Context) (store.Library, error) { return store.Library{}, nil }
func (*emptyApp) Find(context.Context, url.Values) (search.Results, error) {
	return search.Results{}, nil
}
func (*emptyApp) RequiresArticleSeq() bool { return false }
func (*emptyApp) ArticleTarget(context.Context, source.ArticleID) (source.Address, int64, bool, error) {
	return source.Address{}, 0, false, store.ErrNotFound
}

func mockServer(t *testing.T, db AppStore) *Server {
	t.Helper()
	h, err := NewInstalled(db, &httpclient.Client{Policy: httpclient.DefaultPolicy()}, coreHost, false)
	if err != nil {
		t.Fatal(err)
	}
	return h.(*Server)
}

func coreRequest(method, path string, body io.Reader) *http.Request {
	r := httptest.NewRequest(method, path, body)
	r.Host, r.RemoteAddr = coreHost, "127.0.0.1:4567"
	return r
}

func coreResponse(t *testing.T, s http.Handler, r *http.Request, status int) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	if w.Code != status {
		t.Fatalf("%s %s: got %d, want %d", r.Method, r.URL.Path, w.Code, status)
	}
	for key, value := range map[string]string{"Cache-Control": "no-store", "X-Content-Type-Options": "nosniff", "Referrer-Policy": "no-referrer"} {
		if w.Header().Get(key) != value {
			t.Errorf("missing %s", key)
		}
	}
	if !strings.Contains(w.Header().Get("Content-Security-Policy"), "frame-ancestors 'none'") || w.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Error("unsafe browser policy")
	}
	return w
}

func coreSession(t *testing.T, s http.Handler) (*http.Cookie, string, string) {
	t.Helper()
	r := coreRequest("GET", "/", nil)
	r.Header.Set("If-None-Match", "*")
	w := coreResponse(t, s, r, 200)
	cookie := w.Result().Cookies()[0]
	if cookie.Name != "afterlink_session" || cookie.Path != "/" || !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode || !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(cookie.Value) {
		t.Fatal("invalid session")
	}
	csrf := regexp.MustCompile(`name="csrf" value="([0-9a-f]{64})"`).FindStringSubmatch(w.Body.String())
	if len(csrf) != 2 || w.Header().Get("ETag") == "" {
		t.Fatal("missing token or ETag")
	}
	return cookie, csrf[1], w.Header().Get("ETag")
}

func TestCoreBoundaryAndResources(t *testing.T) {
	db := &emptyApp{}
	s := mockServer(t, db)
	for _, path := range []string{"/imports", "/imports/a", "/static/", "/static/assets/fonts/", "/static/base.html", "/not-found", "/articles/42/read"} {
		w := coreResponse(t, s, coreRequest("GET", path, nil), 404)
		if strings.HasSuffix(path, "/read") && (!strings.Contains(w.Header().Get("Content-Security-Policy"), "script-src 'none'; connect-src 'none'") || w.Header().Get("X-DNS-Prefetch-Control") != "off") {
			t.Error("missing reader policy")
		}
	}
	for path, mime := range map[string]string{
		"/static/style.css": "text/css", "/static/live.js": "text/javascript", "/static/ui.js": "text/javascript",
		"/favicon.ico": "image/", "/apple-touch-icon.png": "image/png", "/apple-touch-icon-precomposed.png": "image/png",
		"/static/range.svg": "image/svg+xml", "/static/assets/icons.svg": "image/svg+xml",
		"/static/assets/chevron-down.svg": "image/svg+xml",
		"/static/css/lists.css":           "text/css", "/static/assets/fonts/onest-cyrillic-400-normal.woff2": "font/woff2",
	} {
		w := coreResponse(t, s, coreRequest("GET", path, nil), 200)
		if !strings.HasPrefix(w.Header().Get("Content-Type"), mime) || w.Body.Len() == 0 {
			t.Errorf("invalid resource %s", path)
		}
	}
	for _, host := range []string{"testserver", "127.0.0.1:8124", "localhost:8123", "elsewhere.invalid"} {
		r := coreRequest("GET", "/healthz", nil)
		r.Host = host
		r.Header.Set("X-Forwarded-Host", coreHost)
		coreResponse(t, s, r, 400)
	}
	r := coreRequest("GET", "/healthz", nil)
	r.RemoteAddr = "192.0.2.1:80"
	r.Header.Set("X-Forwarded-For", "127.0.0.1")
	coreResponse(t, s, r, 403)
	if w := coreResponse(t, s, coreRequest("GET", "/healthz", nil), 200); strings.TrimSpace(w.Body.String()) != `{"status":"ok"}` {
		t.Error("unexpected health response")
	}
	db.healthErr = store.ErrDatabase
	coreResponse(t, s, coreRequest("GET", "/healthz", nil), 503)
}

func TestLocalFormsSessionThemeAndReturn(t *testing.T) {
	db := &emptyApp{}
	s := mockServer(t, db)
	cookie, token, etag := coreSession(t, s)
	other, _, otherTag := coreSession(t, s)
	if etag == otherTag {
		t.Fatal("session-independent page")
	}
	r := coreRequest("GET", "/", nil)
	r.AddCookie(cookie)
	r.Header.Set("If-None-Match", etag)
	if coreResponse(t, s, r, 304).Body.Len() != 0 {
		t.Error("304 body")
	}
	post := func(target string) *http.Request {
		v := url.Values{"csrf": {token}, "theme": {"dark"}, "return": {target}}
		r := coreRequest("POST", "/theme", strings.NewReader(v.Encode()))
		r.AddCookie(cookie)
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		return r
	}
	id := strings.Repeat("a", 64)
	for _, target := range []string{
		"", "//elsewhere.invalid", "https://elsewhere.invalid", `/\elsewhere.invalid`, "/%2fother", "/%252fother",
		"/catalog?back=/", "/catalog?size=9", "/catalog?page=2&page=1", "/catalog?unavailable=0", "/catalog?year=0000",
		"/catalog?collection=" + id, "/collection?first=1", "/collection?collection=" + id + "," + id, "/processing#//other",
		"/processing?zone=UTC", "/sources?state=new", "/inbox?subscription_id=-1", "/search?return=/catalog",
		"/search?q=%22", "/search?page=0", "/search?site=other", "/articles/42", "/articles/" + id + "?return=%2F%2Fother",
	} {
		if w := coreResponse(t, s, post(target), 422); w.Header().Get("Location") != "" || w.Header().Get("Set-Cookie") != "" {
			t.Errorf("invalid return caused side effects: %s", target)
		}
	}
	for _, target := range []string{
		"/sources?state=priming", "/inbox?page=2&subscription_id=1", "/search", "/search?q=C%2B%2B&size=10",
		"/processing?period=10&cap=5&zone=UTC#batch-2", "/collection?collection=" + id,
	} {
		if w := coreResponse(t, s, post(target), 303); w.Header().Get("Location") != target {
			t.Error("lost return", target)
		}
	}
	for _, header := range []string{"Origin", "Sec-Fetch-Site"} {
		r := post("/")
		r.Header.Set(header, map[string]string{"Origin": "https://" + coreHost, "Sec-Fetch-Site": "cross-site"}[header])
		coreResponse(t, s, r, 403)
	}
	for _, tc := range []struct {
		origin, site []string
		status       int
	}{
		{[]string{"null"}, nil, 403},
		{[]string{"null"}, []string{"cross-site"}, 403},
		{[]string{"null"}, []string{"same-origin"}, 303},
		{[]string{"null"}, []string{"same-origin", "cross-site"}, 403},
		{[]string{"null", "null"}, []string{"same-origin"}, 403},
		{[]string{"http://elsewhere.invalid"}, []string{"same-origin"}, 403},
	} {
		r := post("/")
		for _, v := range tc.origin {
			r.Header.Add("Origin", v)
		}
		for _, v := range tc.site {
			r.Header.Add("Sec-Fetch-Site", v)
		}
		coreResponse(t, s, r, tc.status)
	}
	r = post("/")
	r.Header.Del("Cookie")
	r.AddCookie(other)
	coreResponse(t, s, r, 403)
	r = post("/")
	r.URL.RawQuery = "csrf=" + token
	r.Body = io.NopCloser(strings.NewReader("theme=dark&return=/"))
	coreResponse(t, s, r, 403)
	r = post("/")
	r.Body = io.NopCloser(strings.NewReader(strings.Repeat("a", 1<<20+1)))
	r.ContentLength = -1
	coreResponse(t, s, r, 413)
	coreResponse(t, mockServer(t, db), post("/"), 403)
	target := "/articles/" + strings.Repeat("a", 64) + "/read?return=" + url.QueryEscape("/catalog?page=2&q=%D0%BF")
	r = post(target)
	r.Header.Set("Origin", "http://"+coreHost)
	w := coreResponse(t, s, r, 303)
	if w.Header().Get("Location") != target || w.Result().Cookies()[0].MaxAge != 31536000 {
		t.Error("theme lost return context or expiry")
	}
}

func TestCoreUploadBoundedAndClean(t *testing.T) {
	s := mockServer(t, &emptyApp{})
	cookie, token, _ := coreSession(t, s)
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", dir)
	for _, tc := range []struct{ size, files, extra, status int }{
		{1, 2, 0, 422}, {20<<20 + 1, 1, 0, 413}, {20 << 20, 1, 0, 404}, {21 << 20, 1, 0, 413}, {1, 1, 21 << 20, 413},
	} {
		var b bytes.Buffer
		mw := multipart.NewWriter(&b)
		if err := mw.WriteField("csrf", token); err != nil {
			t.Fatal(err)
		}
		for range tc.files {
			part, err := mw.CreateFormFile("file", "private.html")
			if err != nil {
				t.Fatal(err)
			}
			if _, err = part.Write(make([]byte, tc.size)); err != nil {
				t.Fatal(err)
			}
		}
		if err = mw.Close(); err != nil {
			t.Fatal(err)
		}
		b.Write(make([]byte, tc.extra))
		r := coreRequest("POST", "/articles/"+strings.Repeat("a", 64)+"/html", &b)
		r.ContentLength = -1
		r.AddCookie(cookie)
		r.Header.Set("Content-Type", mw.FormDataContentType())
		coreResponse(t, s, r, tc.status)
		if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
			t.Fatal("upload leftovers", err)
		}
	}
}

func TestCorePrivateErrors(t *testing.T) {
	s := mockServer(t, &emptyApp{})
	const marker = "PRIVATE_SYNTHETIC_93"
	s.mux.HandleFunc("GET /panic", func(http.ResponseWriter, *http.Request) { panic(marker) })
	s.mux.HandleFunc("GET /error", func(w http.ResponseWriter, r *http.Request) { s.fail(w, r, errors.New(marker)) })
	output, err := os.CreateTemp(t.TempDir(), "diagnostic")
	if err != nil {
		t.Fatal(err)
	}
	stdout, stderr, logger := os.Stdout, os.Stderr, log.Writer()
	defer closeTestResource(t, output)
	defer func() { os.Stdout, os.Stderr = stdout, stderr; log.SetOutput(logger) }()
	os.Stdout, os.Stderr = output, output
	log.SetOutput(output)
	for path, status := range map[string]int{"/panic": 500, "/error": 503} {
		r := coreRequest("GET", path+"?q="+marker, nil)
		if w := coreResponse(t, s, r, status); strings.Contains(w.Body.String(), marker) {
			t.Error("diagnostic leaked to browser")
		}
	}
	if data, err := os.ReadFile(output.Name()); err != nil || bytes.Contains(data, []byte(marker)) {
		t.Error("diagnostic leaked to logs", err)
	}
}
