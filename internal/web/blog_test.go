package web

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/jtprogru/afterlink/internal/httpclient"
)

type blogTransport struct {
	calls  int
	body   string
	status int
}

func (b *blogTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	b.calls++
	if r.URL.String() != "https://www.toptal.com/developers/blog" || r.Method != "GET" || r.Header.Get("Referer") != "" {
		return nil, httpclient.ErrUnsafe
	}
	return &http.Response{StatusCode: b.status, Header: http.Header{"Content-Type": {"text/html"}, "Location": {"https://other.example/PRIVATE"}}, Body: io.NopCloser(strings.NewReader(b.body))}, nil
}

func (d *directFeedSpy) DiscoveryGate(host string) httpclient.Gate { return d }
func (d *directFeedSpy) Reserve(_ context.Context, groups []string, _ func() int64, _ int64) (int64, error) {
	if len(groups) != 1 || groups[0] != "www.toptal.com" {
		return 0, httpclient.ErrUnsafe
	}
	return d.now, nil
}
func (d *directFeedSpy) Extend(context.Context, []string, int64) error { return nil }

func TestDiscoverBlog(t *testing.T) {
	d := &directFeedSpy{inserted: true}
	s := directFeedServer(t, d)
	tr := &blogTransport{status: 200, body: `<a title="RSS" href="/developers/blog.rss"><svg></svg></a><script>PRIVATE</script>`}
	s.client.Transport = tr
	cookie, csrf, _ := coreSession(t, s)
	post := func(path string, fields url.Values, status int) string {
		t.Helper()
		r := coreRequest("POST", path, strings.NewReader(fields.Encode()))
		r.AddCookie(cookie)
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := coreResponse(t, s, r, status)
		body := w.Body.String()
		if strings.Contains(body, "PRIVATE") || strings.Contains(w.Header().Get("Location"), "PRIVATE") {
			t.Fatal("отражены посторонние данные")
		}
		return body
	}
	const path = "/sources/discover"
	const base = "https://www.toptal.com/developers/blog"
	const feed = base + ".rss"
	v := url.Values{"blog_url": {base + "/*"}}
	post(path, v, 403)
	v.Set("csrf", csrf)
	for _, bad := range []string{"", base + "?token=PRIVATE", base + "/x/*/z", base + "#part", "https://localhost/", "https://127.0.0.1/", "http://example.org/"} {
		v.Set("blog_url", bad)
		post(path, v, 422)
	}
	v.Set("blog_url", base+"/*")
	v.Add("blog_url", base)
	post(path, v, 422)
	v.Set("blog_url", base+"/*")
	v.Set("return", "/catalog")
	post(path, v, 422)
	v.Set("return", "/sources?state=active")
	if body := post("/sources", url.Values{"csrf": {csrf}, "feed_url": {base + "/*"}}, 422); !strings.Contains(body, "Найти ленту") || d.action != "" {
		t.Fatal("маска попала в прямые подписки")
	}
	if tr.calls != 0 {
		t.Fatal("GET до проверки формы")
	}
	body := post(path, v, 200)
	for _, want := range []string{`value="` + feed + `"`, `action="/sources"`, `value="/sources?state=active"`, `Добавить и проверить`, `Добавить на паузе`} {
		if !strings.Contains(body, want) {
			t.Fatal("неверный результат", want)
		}
	}
	if tr.calls != 1 || d.action != "" {
		t.Fatal("автоматический опрос или подписка")
	}
	v.Set("blog_url", base)
	tr.body += `<link rel="alternate" type="application/atom+xml" href="/developers/atom">`
	body = post(path, v, 200)
	if strings.Count(body, `type="radio" name="feed_url"`) != 2 || strings.Contains(body, `checked`) || !strings.Contains(body, `>https://www.toptal.com/developers/atom</label>`) {
		t.Fatal("нужен явный выбор между двумя видимыми адресами")
	}
	d.now = 180000
	post(path, v, 429)
	d.now = 0
	tr.status = 302
	post(path, v, 422)
	tr.status = 200
	tr.body = `<a title="RSS" href="https://other.example/PRIVATE">RSS</a>`
	post(path, v, 422)
	if tr.calls != 4 || d.action != "" {
		t.Fatal("лишние запросы или запись")
	}
	post("/sources", url.Values{"csrf": {csrf}, "feed_url": {feed}}, 303)
	if d.action != "add" || d.raw != feed || tr.calls != 4 {
		t.Fatal("не использован обычный путь добавления")
	}
}
