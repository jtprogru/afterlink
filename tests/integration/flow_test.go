package integration_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"io/fs"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jtprogru/afterlink/internal/archive"
	"github.com/jtprogru/afterlink/internal/article"
	"github.com/jtprogru/afterlink/internal/httpclient"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
	"github.com/jtprogru/afterlink/internal/web"
	"golang.org/x/net/html"
)

const localHost = "127.0.0.1:18080"

// Ответы на чтение задаёт сценарий. Из обработчика в читалку передаём именно
// те байты, которые дошли до CheckpointHTML, SaveImage и StageMarkdown.
type flow struct {
	web.AppStore
	t                    *testing.T
	ctx                  context.Context
	client               *httpclient.Client
	handler              http.Handler
	cookie               *http.Cookie
	csrf, calls          string
	ms                   int64
	card                 store.ArticleCard
	added                bool
	work                 store.Work
	files                map[store.Artifact][]byte
	raw, markdown, image []byte
	imageURL, mime       string
	meta                 source.Metadata
	status               int
	body                 string
	feed                 store.FeedLease
	issue                store.FeedIssue
	inbox                store.InboxPage
	processing           store.Processing
	proof                searchReply
}

func newFlow(t *testing.T, rawURL string) *flow {
	t.Helper()
	a, err := source.Resolve(rawURL)
	if err != nil {
		t.Fatal(err)
	}
	f := &flow{t: t, ctx: t.Context(), ms: 1000, files: make(map[store.Artifact][]byte),
		inbox: store.InboxPage{Page: 1},
		card:  store.ArticleCard{ID: a.ArticleID(), Address: a, Seq: 11, Origin: "manual", Status: "waiting"},
		work:  store.Work{Publication: store.Publication{JobID: 31, Operation: "job", Token: "private-token"}},
	}
	f.client = &httpclient.Client{Transport: f, Policy: httpclient.DefaultPolicy(), Now: func() time.Time { return time.UnixMilli(f.ms) }, Random: func(lo, _ int64) int64 { return lo }}
	f.open()
	t.Cleanup(f.done)
	return f
}

func (f *flow) open() {
	f.t.Helper()
	// Клиент интерфейса не опрашивает издателей. Для очереди и лент транспорт подменён.
	h, err := web.NewInstalled(f, &httpclient.Client{Now: f.client.Now, Policy: f.client.Policy}, localHost, true)
	if err != nil {
		f.t.Fatal(err)
	}
	f.handler, f.cookie = web.ObserveHTTP(h), nil
	w := f.request("GET", "/", "", nil, 200)
	for _, c := range (&http.Response{Header: w.Header()}).Cookies() {
		if c.Name == "afterlink_session" {
			f.cookie = c
		}
	}
	if f.cookie == nil {
		f.t.Fatal("нет сессии")
	}
	f.csrf = f.attr(w.Body.String(), "input", "value", "", "csrf")
}

func (f *flow) expect(calls string) {
	f.t.Helper()
	f.done()
	f.calls = calls
}

func (f *flow) done() {
	f.t.Helper()
	if f.calls != "" {
		f.t.Errorf("пропущены вызовы: %s", f.calls)
	}
}

func (f *flow) take(call string) {
	f.t.Helper()
	next, rest, _ := strings.Cut(f.calls, " ")
	if call != next {
		f.t.Fatalf("вызов %q вместо %q", call, next)
	}
	f.calls = rest
}

func (f *flow) request(method, path, mime string, body io.Reader, want int) *httptest.ResponseRecorder {
	f.t.Helper()
	r := httptest.NewRequestWithContext(f.ctx, method, path, body)
	r.Host, r.RemoteAddr = localHost, "127.0.0.1:1234"
	if path == "/api/v1/articles" {
		r.Header.Set("Afterlink-Allow-Generic", "1")
	} else {
		if f.cookie != nil {
			r.AddCookie(f.cookie)
		}
		if method == "POST" {
			r.Header.Set("Origin", "http://"+localHost)
		}
	}
	if mime != "" {
		r.Header.Set("Content-Type", mime)
	}
	w := httptest.NewRecorder()
	f.handler.ServeHTTP(w, r)
	if w.Code != want {
		f.t.Fatalf("%s %s: HTTP %d вместо %d", method, path, w.Code, want)
	}
	return w
}

func (f *flow) get(path string, want int) string {
	f.t.Helper()
	return f.request("GET", path, "", nil, want).Body.String()
}

func (f *flow) post(path string, v url.Values) string {
	f.t.Helper()
	v.Set("csrf", f.csrf)
	return f.request("POST", path, "application/x-www-form-urlencoded", strings.NewReader(v.Encode()), 303).Header().Get("Location")
}

func (f *flow) upload(raw string, want int) string {
	f.t.Helper()
	var b bytes.Buffer
	m := multipart.NewWriter(&b)
	for k, v := range map[string]string{"csrf": f.csrf, "seq": "11", "snapshot_id": "7"} {
		if err := m.WriteField(k, v); err != nil {
			f.t.Fatal(err)
		}
	}
	file, err := m.CreateFormFile("file", "../../браузер.html")
	if err != nil {
		f.t.Fatal(err)
	}
	if _, err := io.WriteString(file, raw); err != nil {
		f.t.Fatal(err)
	}
	if err := m.Close(); err != nil {
		f.t.Fatal(err)
	}
	return f.request("POST", f.path()+"/html", m.FormDataContentType(), &b, want).Header().Get("Location")
}

func (f *flow) attr(body, tag, attr, prefix, name string) string {
	f.t.Helper()
	z := html.NewTokenizer(strings.NewReader(body))
	for {
		switch z.Next() {
		case html.ErrorToken:
			f.t.Fatalf("нет %s[%s] %s %s", tag, attr, prefix, name)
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
			if value != "" && strings.HasPrefix(value, prefix) && (name == "" || name == field) {
				return value
			}
		}
	}
}

func (f *flow) contains(body string, parts ...string) {
	f.t.Helper()
	for _, part := range parts {
		if !strings.Contains(body, part) {
			f.t.Fatalf("нет %q", part)
		}
	}
}

func (f *flow) path() string                                 { return "/articles/" + string(f.card.ID) }
func (*flow) Health(context.Context) error                   { return nil }
func (*flow) RequiresArticleSeq() bool                       { return true }
func (*flow) Library(context.Context) (store.Library, error) { return store.Library{}, nil }

func (f *flow) AddArticles(_ context.Context, addresses []source.Address, now int64) ([]store.ArticleAddition, error) {
	f.take("add")
	if now != f.ms || !slices.Equal(addresses, []source.Address{f.card.Address}) {
		f.t.Fatal("неверный адрес или время", addresses, now)
	}
	return []store.ArticleAddition{{ID: f.card.ID, Inserted: f.added}}, nil
}

func (f *flow) Card(_ context.Context, id source.ArticleID) (store.ArticleCard, error) {
	if id != f.card.ID {
		f.t.Fatal("чужая карточка")
	}
	return f.card, nil
}
func (f *flow) ArticleTarget(ctx context.Context, id source.ArticleID) (source.Address, int64, bool, error) {
	c, err := f.Card(ctx, id)
	return c.Address, c.Current.ID, c.Busy, err
}
func (f *flow) Snapshot(_ context.Context, id source.ArticleID, version int64) (store.Snapshot, error) {
	if id != f.card.ID {
		f.t.Fatal("чужая статья")
	}
	for _, v := range f.card.History {
		if version == 0 || version == v.ID {
			return v, nil
		}
	}
	return store.Snapshot{}, store.ErrNotFound
}
func (f *flow) ReadArtifact(_ context.Context, a store.Artifact) ([]byte, error) {
	data, ok := f.files[a]
	if !ok {
		return nil, fs.ErrNotExist
	}
	return data, nil
}
func (f *flow) ImageHashes(_ context.Context, h store.Artifact) (map[string]bool, error) {
	return map[string]bool{article.ImageHash(f.imageURL): h.ID == 71 && len(f.image) != 0}, nil
}
func (f *flow) ReadImage(_ context.Context, id source.ArticleID, version int64, hash string) ([]byte, string, error) {
	if id != f.card.ID || version != 7 || hash != article.ImageHash(f.imageURL) {
		f.t.Fatal("чужая иллюстрация", version, hash)
	}
	return f.image, f.mime, nil
}

func (f *flow) show(version int64, origin string, raw, md []byte, meta source.Metadata) {
	f.t.Helper()
	file := func(id int64, kind, from string, data []byte) store.Artifact {
		a, err := archive.Describe(f.card.ID, kind, from, data)
		if err != nil {
			f.t.Fatal(err)
		}
		a.ID = id
		f.files[a] = data
		return a
	}
	v := store.Snapshot{ID: version, ArticleID: f.card.ID, Meta: meta, HTML: file(version*10+1, "html", origin, raw), MD: file(version*10+2, "md", "", md)}
	f.card.Current, f.card.Meta, f.card.Status, f.card.ManualPair = v, meta, "saved", origin == "manual"
	f.card.History = append([]store.Snapshot{v}, f.card.History...)
}

func (f *flow) QueueArticle(_ context.Context, id source.ArticleID, mode string, failed, expected int64, seq ...int64) (int64, error) {
	f.take("queue:" + mode)
	if id != f.card.ID || failed != 0 || expected != f.card.Current.ID || !slices.Equal(seq, []int64{f.card.Seq}) {
		f.t.Fatal("параметры задания", mode, failed, expected, seq)
	}
	return f.work.JobID, nil
}
func (f *flow) QueueRebuild(ctx context.Context, id source.ArticleID, expected int64, seq ...int64) (int64, error) {
	return f.QueueArticle(ctx, id, "rebuild", 0, expected, seq...)
}
func (f *flow) job(mode string) {
	f.t.Helper()
	v := url.Values{"mode": {mode}, "seq": {"11"}}
	if f.card.Current.ID != 0 {
		v.Set("snapshot_id", fmt.Sprint(f.card.Current.ID))
	}
	f.post(f.path()+"/jobs", v)
}
func (f *flow) SaveBrowserHTML(_ context.Context, id source.ArticleID, expected int64, raw []byte, seq ...int64) (int64, error) {
	f.take("upload")
	if id != f.card.ID || expected != 7 || !slices.Equal(seq, []int64{11}) || string(raw) != f.body {
		f.t.Fatal("подмена HTML или версии")
	}
	return 8, nil
}
