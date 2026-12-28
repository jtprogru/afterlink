package httpclient

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

func TestValidateURL(t *testing.T) {
	for _, u := range []string{
		"http://news.example/",
		"https://secret@news.example/",
		"https://news.example:443/",
		"https://news.example:/",
		"https://localhost/",
		"https://localhost.localdomain/",
		"https://news.local/",
		"https://news.internal/",
		"https://127.0.0.1/",
		"https://[::1]/",
		"https://127.1/",
		"https://127.0.0.0x1/",
		"https://.example/",
		"https://не-ascii.example/",
		"https://K.example/",
		"https://news.example/./a",
		"https://news.example/%2e%2E/a",
		"https://news.example/%252e/a",
		"https://news.example/a%2fb",
		"https://news.example/a%2fbя",
		"https://news.example/a%5cb",
		"https://news.example/a\\b",
		"https://news.example/\t",
		"https://news.example/?x=%0d",
		"https://news.example/?x=%",
		"https://news.example/#",
		"https://news.example/?access_%74oken=secret",
		"https://news.example/?api_key=secret",
		"https://news.example/" + strings.Repeat("q", 8192),
	} {
		if _, err := ValidateURL(u); !errors.Is(err, ErrUnsafe) || strings.Contains(err.Error(), "secret") {
			t.Errorf("unsafe accepted: %.60s %v", u, err)
		}
	}
	u, err := ValidateURL("https://News.Example/rss?z=1&z=2&a=ru%2Fen")
	if err != nil || u.String() != "https://news.example/rss?z=1&z=2&a=ru%2Fen" {
		t.Fatal(u, err)
	}
}

func closeTest(t *testing.T, c io.Closer) {
	if err := c.Close(); err != nil {
		t.Error(err)
	}
}

type peerConn struct {
	net.Conn
	remote net.Addr
}

func (c peerConn) RemoteAddr() net.Addr { return c.remote }

func TestPinnedDial(t *testing.T) {
	public := netip.MustParseAddr("93.184.216.34")
	for _, s := range []string{"0.0.0.0", "127.1.1.1", "169.254.169.254", "192.168.1.1", "100.64.0.1",
		"10.0.0.1", "192.0.2.1", "198.18.0.1", "203.0.113.1", "224.0.0.1", "240.1.2.3",
		"::ffff:127.0.0.1", "::1", "fc00::1", "fe80::a", "2001:db8::1", "64:ff9b::1", "2002:7f00:1::",
		"3fff::1",
	} {
		lookup := func(context.Context, string, string) ([]netip.Addr, error) {
			return []netip.Addr{public, netip.MustParseAddr(s)}, nil
		}
		_, err := dialPublic(t.Context(), "tcp", "news.example:443", lookup, func(context.Context, string, string) (net.Conn, error) { t.Fatal("dialed mixed DNS"); return nil, nil })
		if !errors.Is(err, ErrUnsafe) {
			t.Fatal(s, err)
		}
	}
	lookup := func(_ context.Context, network, name string) ([]netip.Addr, error) {
		if name != "news.example." || network != "ip" {
			t.Fatal(name, network)
		}
		return []netip.Addr{public}, nil
	}
	for _, ip := range []string{"127.0.0.1", "93.184.216.35", public.String()} {
		a, b := net.Pipe()
		defer closeTest(t, b)
		conn, err := dialPublic(t.Context(), "tcp", "news.example:443", lookup, func(_ context.Context, _, addr string) (net.Conn, error) {
			if addr != "93.184.216.34:443" {
				t.Fatal(addr)
			}
			return peerConn{a, &net.TCPAddr{IP: net.ParseIP(ip), Port: 443}}, nil
		})
		if ip == public.String() {
			if err != nil {
				t.Fatal(err)
			}
			closeTest(t, conn)
		} else if !errors.Is(err, ErrUnsafe) {
			t.Fatal(err)
		}
	}
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:8080")
	tr := newTransport(t.Context(), 0)
	if tr.Proxy != nil || !tr.DisableCompression || !tr.DisableKeepAlives || tr.Protocols.HTTP2() || !tr.Protocols.HTTP1() || tr.MaxResponseHeaderBytes == 0 || tr.TLSClientConfig != nil && tr.TLSClientConfig.InsecureSkipVerify {
		t.Fatal("unsafe transport settings")
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func response(status int, mime, body string) *http.Response {
	h := make(http.Header)
	h.Set("Content-Type", mime)
	return &http.Response{StatusCode: status, Header: h, ContentLength: -1, Body: io.NopCloser(strings.NewReader(body))}
}
func testClient(rt roundTrip) *Client {
	return &Client{Policy: DefaultPolicy(), Transport: rt, Now: func() time.Time { return time.UnixMilli(100000) }, Random: func(lo, hi int64) int64 { return lo }}
}
func testRequest(kind string, gate Gate) Request {
	addr, _ := source.Resolve("https://habr.com/ru/articles/1/")
	r := Request{Kind: kind, URL: addr.URL, Address: addr, Attempt: 1, Gate: gate}
	switch kind {
	case "img":
		r.URL = "https://habrastorage.org/a.jpg"
	case "feed":
		r.URL = "https://news.example/rss?lang=ru"
		r.Groups = []string{"news.example", "habr.com"}
	}
	return r
}

type failingCloseBody struct{ io.Reader }

func (failingCloseBody) Close() error { return errors.New("secret") }

func TestGetBodyCloseError(t *testing.T) {
	g := newTestGate(t, "habr.com")
	c := testClient(func(*http.Request) (*http.Response, error) {
		resp := response(200, "text/html", "текст")
		resp.Body = failingCloseBody{resp.Body}
		return resp, nil
	})
	r, err := c.Get(t.Context(), testRequest("html", g))
	g.check(1, 0)
	if err != ErrTransport || !r.Sent || !r.Temporary || r.RetryAt != 105000 || r.Body != nil {
		t.Fatal(r, err)
	}
}

func TestFeedTokenOnlyAtDelivery(t *testing.T) {
	g := newTestGate(t, "news.example", "habr.com")
	const raw = "https://news.example/marker%2Dpath/rss?hub=a&token=query%2Fmarker&hub=b"
	calls := 0
	c := testClient(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.Method != "GET" || r.URL.String() != raw || r.Header.Get("Cookie")+r.Header.Get("Referer")+r.Header.Get("Authorization") != "" {
			t.Fatal("изменился запрос к ленте")
		}
		h := response(302, "text/html", "")
		h.Header.Set("Location", "https://other.example/")
		return h, nil
	})
	for _, bad := range []string{"https://localhost/rss?token=x", "https://news.example:443/rss?token=x", "https://news.example/%2e%2e/rss?token=x", "https://other.example/rss?token=x", raw + "&Pass%77ord=x", raw + "#x", raw + "%0a", raw + "%"} {
		r := testRequest("feed", g)
		r.URL = bad
		if resp, err := c.Get(t.Context(), r); !errors.Is(err, ErrUnsafe) || resp.Sent {
			t.Fatal("разрешена небезопасная цель ленты")
		}
	}
	if _, err := ValidateURL(raw); !errors.Is(err, ErrUnsafe) {
		t.Fatal("расширена общая политика URL")
	}
	img := testRequest("img", g)
	img.URL += "?token=query-marker"
	if resp, err := c.Get(t.Context(), img); !errors.Is(err, ErrUnsafe) || resp.Sent {
		t.Fatal("токен разрешён для иллюстраций")
	}
	g.check(0, 0)
	r := testRequest("feed", g)
	r.URL = raw
	r.Headers = http.Header{"Authorization": {"secret"}, "Cookie": {"secret"}, "Referer": {raw}}
	resp, err := c.Get(t.Context(), r)
	g.check(1, 0)
	if err != nil || resp.Status != 302 || calls != 1 || resp.Headers.Get("Location") != "" {
		t.Fatal(resp.Status, calls, err)
	}
}

func TestGetReservation(t *testing.T) {
	g := newTestGate(t, "news.example", "habr.com")
	calls := 0
	c := testClient(func(r *http.Request) (*http.Response, error) {
		g.check(2, 0)
		calls++
		if r.URL.RawQuery != "lang=ru" || r.Method != "GET" || r.Header.Get("Accept-Encoding") != "identity" ||
			!strings.Contains(r.Header.Get("User-Agent"), "Afterlink") ||
			!strings.Contains(r.Header.Get("Accept"), "application/atom+xml") || r.Header.Get("If-None-Match") != `W/"v1"` || r.Header.Get("If-Modified-Since") != "" ||
			strings.Contains(r.Header.Get("Authorization")+r.Header.Get("Referer")+r.Header.Get("Cookie"), "secret") {
			t.Fatal(r.Header)
		}
		h := response(429, "text/html", "secret")
		h.Body = failingCloseBody{h.Body}
		h.Header.Set("Retry-After", "60")
		return h, nil
	})
	req := testRequest("feed", g)
	req.Headers = http.Header{"Cookie": {"secret"}, "Referer": {"secret"}, "Authorization": {"secret"}, "If-None-Match": {`W/"v1"`}, "If-Modified-Since": {"bad"}}
	req.Attempt = 3
	g.reserveErr = store.ErrLease
	if r, err := c.Get(t.Context(), req); !errors.Is(err, store.ErrLease) || r.Sent || calls != 0 {
		t.Fatal(r, err)
	}
	g.check(1, 0)
	g.reserveErr = nil
	if r, err := c.Get(t.Context(), req); err != nil || !r.Sent || r.Status != 429 || !r.Temporary || r.RetryAt != 160000 || r.Body != nil {
		t.Fatal(r, err)
	}
	g.check(2, 160000)
	g.until = 160000
	article := newTestGate(t, "habr.com")
	article.until = 160000
	for _, other := range []Request{testRequest("img", article), testRequest("html", article), testRequest("feed", g)} {
		if r, err := c.Get(t.Context(), other); err != nil || r.Sent || r.Status != 0 || r.Until != 160000 || r.Temporary || r.RetryAt != 0 {
			t.Fatal(other.Kind, r, err)
		}
	}
	g.check(3, 160000)
	article.check(2, 0)
	if calls != 1 {
		t.Fatal(calls)
	}
}

func TestGenericRequestBoundary(t *testing.T) {
	g := newTestGate(t, "notes.example")
	calls := 0
	c := testClient(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.URL.String() == "https://notes.example/feed" {
			g.check(1, 0)
			resp := response(429, "text/html", "")
			resp.Header.Set("Retry-After", "60")
			return resp, nil
		}
		return response(200, "text/html", "OK"), nil
	})
	get := func(req Request, want error) Response {
		t.Helper()
		r, err := c.Get(t.Context(), req)
		if !errors.Is(err, want) || want != nil && r.Sent {
			t.Fatalf("%s: %v, sent=%t", req.Kind, err, r.Sent)
		}
		return r
	}
	req := testRequest("html", g)
	req.URL = "https://notes.example/post?x=1&x=2"
	var err error
	req.Address, err = source.Resolve(req.URL)
	if err != nil {
		t.Fatal(err)
	}
	forged := req
	forged.Address.URL += "&other=1"
	get(forged, ErrUnsafe)
	image := req
	image.Kind = "img"
	for _, image.URL = range []string{"http://cdn.example/a.png", "https://127.0.0.1/a.png", "https://cdn.example/a.png?token=private", "https://host.local/a.png"} {
		get(image, ErrUnsafe)
	}
	image.URL = "https://cdn.example/a.png"
	image.Address = forged.Address
	get(image, ErrUnsafe)
	image.Address = req.Address
	g.check(0, 0)
	feed := testRequest("feed", g)
	feed.URL, feed.Groups = "https://notes.example/feed", []string{"notes.example"}
	if r := get(feed, nil); !r.Sent || r.Status != 429 || !r.Temporary || r.RetryAt != 160000 {
		t.Fatal(r)
	}
	g.check(1, 160000)
	g.until = 160000
	if r := get(image, nil); r.Sent || r.Until != 160000 {
		t.Fatal("картинка обошла паузу издателя", r)
	}
	if r := get(req, nil); r.Sent || r.Until != 160000 {
		t.Fatal(r)
	}
	g.check(3, 160000)
	if calls != 1 {
		t.Fatal("запрос во время паузы", calls)
	}
	other := newTestGate(t, "not-habr.com")
	req.Gate = other
	req.URL = "https://not-habr.com/ru/articles/1/"
	req.Address, err = source.Resolve(req.URL)
	if err != nil {
		t.Fatal(err)
	}
	if r := get(req, nil); r.Status != 200 || calls != 2 {
		t.Fatal(r, calls)
	}
	other.check(1, 0)
}

func TestFeedBoundary(t *testing.T) {
	g := newTestGate(t)
	c := testClient(func(*http.Request) (*http.Response, error) { t.Fatal("unexpected GET"); return nil, nil })
	for kind, u := range map[string]string{"html": "https://habr.com/ru/articles/2/", "img": "https://evil.example/x", "feed": "https://secret@news.example/"} {
		req := testRequest(kind, g)
		req.URL = u
		if r, err := c.Get(t.Context(), req); !errors.Is(err, ErrUnsafe) || r.Sent {
			t.Fatal(r, err)
		}
	}
	g.check(0, 0)
	now := int64(100000)
	c.Now = func() time.Time { return time.UnixMilli(now) }
	for _, tc := range []struct {
		kind                 string
		status               int
		mime, body, encoding string
		want                 error
	}{
		{"html", 200, "text/html; charset=UTF-8", "текст", "", nil},
		{"html", 200, "text/html", "\xff", "", ErrResponse},
		{"html", 200, "text/plain", "text", "", ErrResponse},
		{"html", 200, "text/html", strings.Repeat("x", 8<<20+1), "", ErrResponse},
		{"feed", 200, "text/xml", strings.Repeat("x", 5<<20), "", nil},
		{"feed", 200, "text/xml", strings.Repeat("x", 5<<20+1), "", ErrResponse},
		{"feed", 200, "application/xml", "xml", "gzip", ErrResponse},
		{"feed", 200, "text/html", "html", "", ErrResponse},
		{"feed", 200, "application/atom+xml; charset=windows-1251", "x", "", ErrResponse},
		{"feed", 304, "", "", "", ErrResponse},
		{"feed", 302, "", "", "", nil},
		{"img", 200, "image/png", "\x89PNG\r\n\x1a\n", "", nil},
		{"img", 200, "image/jpeg", "\x89PNG\r\n\x1a\n", "", ErrResponse},
		{"img", 200, "image/svg+xml", "<svg/>", "", ErrResponse},
		{"img", 302, "text/html", "", "", nil},
		{"html", 503, "text/html", "secret", "", nil},
	} {
		now += 4200
		g := newTestGate(t, "habr.com")
		if tc.kind == "feed" {
			g = newTestGate(t, "news.example", "habr.com")
		}
		g.now = now
		c.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
			resp := response(tc.status, tc.mime, tc.body)
			resp.Header.Set("Location", "https://localhost/private")
			resp.Header.Set("Retry-After", "60")
			if tc.encoding != "" {
				resp.Header.Set("Content-Encoding", tc.encoding)
			}
			return resp, nil
		})
		r, err := c.Get(t.Context(), testRequest(tc.kind, g))
		g.check(1, 0)
		if !errors.Is(err, tc.want) || !r.Sent || (err != nil || tc.status != 200) && r.Body != nil ||
			err == nil && (r.Status != tc.status || r.Status == 200 && len(r.Body) != len(tc.body)) {
			t.Fatalf("%s %d %s: %v status=%d body=%d", tc.kind, tc.status, tc.mime, err, r.Status, len(r.Body))
		}
		if tc.status == 503 && (!r.Temporary || r.RetryAt != now+60000) {
			t.Fatal(r)
		}
	}
}

func TestGetTransportErrors(t *testing.T) {
	for _, tc := range []struct{ cause, want error }{{errors.New("secret"), ErrTransport}, {context.DeadlineExceeded, ErrTransport}, {x509.UnknownAuthorityError{}, ErrUnsafe}, {ErrUnsafe, ErrUnsafe}} {
		g := newTestGate(t, "habr.com")
		c := testClient(func(*http.Request) (*http.Response, error) { return nil, tc.cause })
		r, err := c.Get(t.Context(), testRequest("html", g))
		g.check(1, 0)
		if !errors.Is(err, tc.want) || !r.Sent || strings.Contains(err.Error(), "secret") || r.Temporary != (tc.want == ErrTransport) || r.Temporary && r.RetryAt != 105000 {
			t.Fatal(r, err)
		}
	}
}

func TestGetLostOwner429(t *testing.T) {
	g := newTestGate(t, "habr.com")
	calls := 0
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	c := testClient(func(*http.Request) (*http.Response, error) {
		g.check(1, 0)
		calls++
		cancel()
		resp := response(429, "text/plain", "")
		resp.Header.Set("Retry-After", "60")
		return resp, nil
	})
	if r, err := c.Get(ctx, testRequest("img", g)); !errors.Is(err, context.Canceled) || !r.Sent || r.Status != 429 || !r.Temporary || r.RetryAt != 160000 {
		t.Fatal(r, err)
	}
	g.check(1, 160000)
	g.until = 160000
	if r, err := c.Get(t.Context(), testRequest("html", g)); err != nil || r.Sent || r.Until != 160000 || calls != 1 {
		t.Fatal(r, err, calls)
	}
	g.check(2, 160000)
}

func TestGetConditionalFeed(t *testing.T) {
	g := newTestGate(t, "news.example", "habr.com")
	req := testRequest("feed", g)
	const date = "Wed, 21 Oct 2015 07:28:00 GMT"
	req.Headers = http.Header{"If-Modified-Since": {date}, "If-None-Match": {"\"bad\"\r\nAuthorization: secret"}}
	c := testClient(func(r *http.Request) (*http.Response, error) {
		if r.Header.Get("If-Modified-Since") != date || r.Header.Get("If-None-Match") != "" {
			t.Fatal(r.Header)
		}
		resp := response(304, "", "unused")
		resp.Header.Set("ETag", `"new"`)
		resp.Header.Set("Last-Modified", "invalid")
		resp.Header.Set("Set-Cookie", "secret")
		return resp, nil
	})
	r, err := c.Get(t.Context(), req)
	g.check(1, 0)
	if err != nil || r.Status != 304 || len(r.Headers) != 1 || r.Headers.Get("ETag") != `"new"` || r.Body != nil {
		t.Fatal(r, err)
	}
}

type stalledBody struct {
	ctx    context.Context
	closed bool
}

func (b *stalledBody) Read([]byte) (int, error) { <-b.ctx.Done(); return 0, b.ctx.Err() }
func (b *stalledBody) Close() error             { b.closed = true; return nil }

func TestGetDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var body *stalledBody
		c := testClient(func(r *http.Request) (*http.Response, error) {
			body = &stalledBody{ctx: r.Context()}
			resp := response(200, "text/html", "")
			resp.Body = body
			return resp, nil
		})
		c.Policy.Timeout = 12 * time.Second
		c.Now = time.Now
		g := newTestGate(t, "habr.com")
		start := time.Now()
		g.now = start.UnixMilli()
		r, err := c.Get(t.Context(), testRequest("html", g))
		g.check(1, 0)
		if !errors.Is(err, ErrTransport) || !body.closed || time.Since(start) != 12*time.Second || r.RetryAt != start.UnixMilli()+17000 || r.Body != nil {
			t.Fatal(r, err, time.Since(start))
		}
	})
}

func TestTransportTLSName(t *testing.T) {
	// This pipe accepts only a TLS ClientHello, never a GET or a proxy CONNECT.
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:8080")
	tr := newTransport(t.Context(), 0)
	seen := make(chan string, 1)
	tr.DialContext = func(_ context.Context, _, addr string) (net.Conn, error) {
		if addr != "news.example:443" {
			t.Errorf("unexpected target %s", addr)
			return nil, ErrUnsafe
		}
		a, b := net.Pipe()
		go func() {
			defer closeTest(t, b)
			srv := tls.Server(b, &tls.Config{GetConfigForClient: func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
				seen <- hello.ServerName
				return nil, errors.New("no certificate")
			}})
			_ = srv.Handshake()
			close(seen)
		}()
		return a, nil
	}
	req, err := http.NewRequestWithContext(t.Context(), "GET", "https://news.example/", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tr.RoundTrip(req); err == nil {
		t.Fatal("accepted missing certificate")
	}
	select {
	case name := <-seen:
		if name != "news.example" {
			t.Fatal(name)
		}
	default:
		t.Fatal("missing TLS ClientHello")
	}
}
