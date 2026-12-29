//go:build slice && !pgapp

package integration_test

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jtprogru/afterlink/internal/httpclient"
	"github.com/jtprogru/afterlink/internal/migrate"
	"github.com/jtprogru/afterlink/internal/search"
	"github.com/jtprogru/afterlink/internal/store"
	"github.com/jtprogru/afterlink/internal/web"
	"github.com/jtprogru/afterlink/internal/worker"
	"golang.org/x/net/html"
)

const host = "127.0.0.1:18080"
const rootName = "Чистая библиотека"

type installation struct {
	*testing.T
	*store.Store
	client  *httpclient.Client
	handler http.Handler
	cookie  *http.Cookie
	csrf    string
	ms      atomic.Int64
	pending []response
	calls   int
}

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func root(t *testing.T) string {
	t.Helper()
	parent, err := filepath.EvalSymlinks(t.TempDir())
	check(t, err)
	return filepath.Join(parent, rootName)
}

func tree(t *testing.T, parent string) map[string]string {
	t.Helper()
	state := map[string]string{}
	check(t, filepath.WalkDir(parent, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		key := strings.TrimPrefix(path, parent)
		state[key] = d.Type().String()
		if d.Type().IsRegular() {
			b, err := os.ReadFile(path)
			state[key] = fmt.Sprintf("%x", sha256.Sum256(b))
			return err
		}
		if d.Type()&os.ModeSymlink != 0 {
			state[key], err = os.Readlink(path)
		}
		return err
	}))
	return state
}

func refusedRoots(t *testing.T) {
	for _, kind := range []string{"missing", "foreign", "zero", "unknown", "incomplete", "symlink", "escape", "interrupted"} {
		t.Run(kind, func(t *testing.T) {
			dir := root(t)
			parent := filepath.Dir(dir)
			file := filepath.Join(dir, "afterlink.sqlite3")
			outside := filepath.Join(parent, "посторонний")
			check(t, os.WriteFile(outside, []byte("не менять"), 0600))
			switch kind {
			case "missing":
			case "foreign":
				check(t, os.Mkdir(dir, 0700))
				check(t, os.WriteFile(file, []byte("чужой формат"), 0600))
			case "escape":
				dir += "/../другой"
			default:
				check(t, store.Init(t.Context(), dir))
			}
			switch kind {
			case "zero":
				check(t, os.Truncate(file, 0))
			case "unknown":
				check(t, os.WriteFile(file, []byte("не SQLite"), 0600))
			case "incomplete":
				check(t, os.Remove(filepath.Join(dir, "objects")))
			case "symlink":
				check(t, os.Remove(file))
				check(t, os.Symlink(outside, file))
			case "interrupted":
				check(t, os.Rename(filepath.Join(dir, ".afterlink"), filepath.Join(dir, ".afterlink-init")))
			}
			before := tree(t, parent)
			if _, err := migrate.CheckSource(t.Context(), dir); err == nil {
				t.Fatal("мигратор принял недопустимый корень")
			}
			for _, ro := range []bool{false, true} {
				if s, err := store.Open(t.Context(), dir, ro); err == nil {
					check(t, s.Close())
					t.Fatal("открыт недопустимый корень")
				}
			}
			if kind != "missing" && store.Init(t.Context(), dir) == nil {
				t.Fatal("инициализирован недопустимый корень")
			}
			if !maps.Equal(tree(t, parent), before) {
				t.Fatal("при отказе изменились файлы")
			}
		})
	}
}

func install(t *testing.T) *installation {
	t.Helper()
	dir := root(t)
	check(t, os.Mkdir(dir, 0700))
	start := make(chan struct{})
	results := make(chan error, 2)
	for range 2 {
		go func() { <-start; results <- store.Init(t.Context(), dir) }()
	}
	close(start)
	if a, b := <-results, <-results; (a == nil) == (b == nil) {
		t.Fatalf("ожидался один успешный init, получено: %v / %v", a, b)
	}
	f := &installation{T: t}
	f.ms.Store(1000)
	f.client = &httpclient.Client{Transport: f, Policy: httpclient.DefaultPolicy(), Now: func() time.Time { return time.UnixMilli(f.ms.Load()) }, Random: func(lo, hi int64) int64 { return lo }}
	t.Cleanup(func() {
		if f.Store != nil {
			check(t, f.Close())
		}
	})
	f.open(dir)
	return f
}

func (f *installation) open(dir string) {
	f.Helper()
	var err error
	f.Store, err = store.Open(f.Context(), dir, false)
	check(f.T, err)
	f.client.Store = f.Store
	f.handler, err = web.New(f.Store, f.client, host)
	check(f.T, err)
	f.cookie = nil
	w := f.request("GET", "/", nil, "")
	f.status(w, 200)
	for _, c := range w.Result().Cookies() {
		if c.Name == "afterlink_session" {
			f.cookie = c
		}
	}
	if f.cookie == nil {
		f.Fatal("нет сессии")
	}
	f.csrf = f.attribute(w.Body.String(), "input", "value", "", "csrf")
}

// Проверки истории и порчи файлов продолжаются на независимой копии закрытой установки.
func (f *installation) restoreColdCopy() {
	f.Helper()
	src, dst, id := f.Dir, root(f.T), f.InstanceID
	want := migrate.Summary{
		Articles: f.number(`SELECT count(*) FROM articles`), Snapshots: f.number(`SELECT count(*) FROM snapshots`),
		Objects: f.number(`SELECT count(*) FROM artifacts`), Bytes: f.number(`SELECT sum(size) FROM artifacts`),
	}
	check(f.T, f.Close())
	f.Store = nil
	before := tree(f.T, src)
	check(f.T, fs.WalkDir(os.DirFS(src), ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		target := filepath.Join(dst, name)
		if d.IsDir() {
			return os.Mkdir(target, 0700)
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("неожиданный файл %s", name)
		}
		data, err := os.ReadFile(filepath.Join(src, name))
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, 0600)
	}))
	if !maps.Equal(tree(f.T, dst), before) {
		f.Fatal("неполная копия")
	}
	got, err := migrate.CheckSource(f.Context(), dst)
	check(f.T, err)
	if got != want || !maps.Equal(tree(f.T, dst), before) {
		f.Fatalf("проверка изменила копию или потеряла данные: %+v вместо %+v", got, want)
	}
	f.Logf("Проверка холодной копии: %+v", got)
	// Индекс привязан к прежним файлам. Изолируем весь комплект в копии.
	for _, name := range []string{"search.sqlite3", "search.writer.lock", "search.generation.lock"} {
		check(f.T, os.Rename(filepath.Join(dst, name), filepath.Join(filepath.Dir(dst), name)))
	}
	f.open(dst)
	if f.InstanceID != id {
		f.Fatal("изменился идентификатор библиотеки")
	}
	_, err = search.Rebuild(f.Context(), f.Store)
	check(f.T, err)
	f.find("последняя редакция", f.number(`SELECT current_snapshot_id FROM articles WHERE id=?`, bID))
}

func (f *installation) restart() {
	f.Helper()
	check(f.T, f.Close())
	f.open(f.Dir)
}

// Вне ожидаемой последовательности ответов любой внешний GET — ошибка.
type response struct {
	url               string
	status            int
	mime, body        string
	etag, conditional string
}

func (f *installation) RoundTrip(r *http.Request) (*http.Response, error) {
	f.calls++
	f.Logf("GET %d: t=%d ms, %s", f.calls, f.ms.Load(), r.URL.Hostname())
	if len(f.pending) == 0 {
		f.Errorf("лишний запрос %s", r.URL.Hostname())
		return nil, errors.New("сеть закрыта")
	}
	next := f.pending[0]
	f.pending = f.pending[1:]
	if r.Method != "GET" || r.URL.String() != next.url || r.Header.Get("If-None-Match") != next.conditional {
		f.Errorf("запрос %d не соответствует сценарию", f.calls)
		return nil, errors.New("неожиданный запрос")
	}
	h := make(http.Header)
	if next.mime != "" {
		h.Set("Content-Type", next.mime)
	}
	if next.etag != "" {
		h.Set("ETag", next.etag)
	}
	if next.status == 429 {
		h.Set("Retry-After", "60")
	}
	// К моменту получения HTML срок обычной паузы перед запросом рисунка уже прошёл.
	if next.mime == "text/html" {
		f.ms.Add(5000)
	}
	return &http.Response{StatusCode: next.status, Header: h, ContentLength: int64(len(next.body)), Body: io.NopCloser(strings.NewReader(next.body))}, nil
}

func (f *installation) consumed() {
	f.Helper()
	if len(f.pending) != 0 {
		f.Fatalf("пропущено запросов: %d", len(f.pending))
	}
}

func (f *installation) once(replies ...response) {
	f.Helper()
	f.pending = replies
	_, err := worker.New(f.Store, f.client).Once(f.Context())
	check(f.T, err)
	f.consumed()
}

func (f *installation) request(method, path string, body io.Reader, mime string) *httptest.ResponseRecorder {
	r := httptest.NewRequestWithContext(f.Context(), method, path, body)
	r.Host = host
	r.RemoteAddr = "127.0.0.1:1234"
	if f.cookie != nil {
		r.AddCookie(f.cookie)
	}
	if method == "POST" {
		r.Header.Set("Origin", "http://"+host)
		r.Header.Set("Content-Type", mime)
	}
	w := httptest.NewRecorder()
	f.handler.ServeHTTP(w, r)
	if w.Code >= 400 {
		f.Logf("%s %s: HTTP %d", method, r.URL.Path, w.Code)
	}
	return w
}

func (f *installation) status(w *httptest.ResponseRecorder, want int) {
	f.Helper()
	if w.Code != want {
		f.Fatalf("получен HTTP %d вместо %d", w.Code, want)
	}
}

func (f *installation) get(path string, want int) string {
	f.Helper()
	w := f.request("GET", path, nil, "")
	f.status(w, want)
	return w.Body.String()
}

func (f *installation) form(path string, v url.Values) *httptest.ResponseRecorder {
	if v == nil {
		v = url.Values{}
	}
	v.Set("csrf", f.csrf)
	return f.request("POST", path, strings.NewReader(v.Encode()), "application/x-www-form-urlencoded")
}

func (f *installation) post(path string, v url.Values) string {
	f.Helper()
	w := f.form(path, v)
	f.status(w, 303)
	return w.Header().Get("Location")
}

func (f *installation) upload(card, page string) {
	f.Helper()
	var buf bytes.Buffer
	m := multipart.NewWriter(&buf)
	check(f.T, m.WriteField("csrf", f.csrf))
	file, err := m.CreateFormFile("file", "../../браузер.html")
	check(f.T, err)
	_, err = io.WriteString(file, page)
	check(f.T, err)
	check(f.T, m.Close())
	f.status(f.request("POST", card+"/html", &buf, m.FormDataContentType()), 303)
}

func (f *installation) attribute(page, tag, attr, prefix, name string) string {
	f.Helper()
	z := html.NewTokenizer(strings.NewReader(page))
	for {
		switch z.Next() {
		case html.ErrorToken:
			f.Fatalf("нет %s[%s] %s %s", tag, attr, prefix, name)
		case html.StartTagToken, html.SelfClosingTagToken:
			tok := z.Token()
			if tok.Data != tag {
				continue
			}
			var value, field string
			for _, a := range tok.Attr {
				if a.Key == attr {
					value = a.Val
				}
				if a.Key == "name" {
					field = a.Val
				}
			}
			if value != "" && strings.HasPrefix(value, prefix) && (name == "" || field == name) {
				return value
			}
		}
	}
}

func (f *installation) number(q string, args ...any) int64 {
	f.Helper()
	var n int64
	check(f.T, f.DB.QueryRowContext(f.Context(), q, args...).Scan(&n))
	return n
}

func (f *installation) expect(q string, args ...any) {
	f.Helper()
	if f.number(q, args...) != 1 {
		f.Fatalf("не выполнено: %s", q)
	}
}

func (f *installation) contains(body string, parts ...string) {
	f.Helper()
	for _, p := range parts {
		if !strings.Contains(body, p) {
			f.Fatalf("нет %q", p)
		}
	}
}
