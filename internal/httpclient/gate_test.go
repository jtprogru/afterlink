package httpclient

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jtprogru/afterlink/internal/store"
)

type testGate struct {
	t         *testing.T
	reserves  int
	extendCtx context.Context
	until     int64
	err       error
}

func (g *testGate) Reserve(ctx context.Context, groups []string, clock func() int64, spacing int64) (int64, error) {
	g.t.Helper()
	now := clock()
	next := now + spacing
	if ctx.Err() != nil || !slices.Equal(groups, []string{"habr.com"}) || now != 100 || next != 4300 {
		g.t.Fatal(groups, now, next, ctx.Err())
	}
	g.reserves++
	return g.until, g.err
}

func (g *testGate) Extend(ctx context.Context, groups []string, until int64) error {
	g.t.Helper()
	if ctx.Err() != nil || !slices.Equal(groups, []string{"habr.com"}) {
		g.t.Fatal(groups, ctx.Err())
	}
	g.extendCtx = ctx
	g.until = until
	return g.err
}

func TestBlogRequest(t *testing.T) {
	g := &testGate{t: t}
	body := `<a href="/blog.rss" title="RSS">RSS</a>`
	status := 200
	c := testClient(t, func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != "https://habr.com/blog" || r.Header.Get("Accept") != "text/html" || r.Header.Get("If-None-Match") != "" {
			t.Fatal("лишние реквизиты или неожиданный запрос")
		}
		return response(status, "text/html", body), nil
	})
	c.Now = func() time.Time { return time.UnixMilli(100) }
	r := Request{Kind: "blog", URL: "https://habr.com/blog", Groups: []string{"habr.com"}, Gate: g, Attempt: 1, Headers: http.Header{"If-None-Match": {`"etag"`}}}
	if out, err := c.Get(t.Context(), r); err != nil || string(out.Body) != body {
		t.Fatal("не принят HTML страницы блога", err)
	}
	for _, raw := range []string{"https://other.example/blog", "https://habr.com/blog?x=1", "https://habr.com/blog/*", "https://habr.com/blog/%2a", "https://127.0.0.1/blog"} {
		bad := r
		bad.URL = raw
		if out, err := c.Get(t.Context(), bad); !errors.Is(err, ErrUnsafe) || out.Sent {
			t.Fatal("запрещённый адрес", raw, err)
		}
	}
	if g.reserves != 1 {
		t.Fatal("резерв до валидации")
	}
	body = strings.Repeat("x", (2<<20)+1)
	if _, err := c.Get(t.Context(), r); !errors.Is(err, ErrResponse) {
		t.Fatal("лимит HTML", err)
	}
	status = 302
	if out, err := c.Get(t.Context(), r); err != nil || out.Status != 302 || len(out.Body) != 0 || out.Headers != nil {
		t.Fatal("переход", err)
	}
}

func TestGetGate(t *testing.T) {
	synctest.Test(t, testGetGate)
}

func testGetGate(t *testing.T) {
	g := &testGate{t: t}
	ctx, cancel := context.WithCancel(context.WithValue(t.Context(), g, "запрос"))
	defer cancel()
	calls := 0
	c := testClient(t, func(*http.Request) (*http.Response, error) {
		calls++
		cancel()
		resp := response(429, "text/plain", "")
		resp.Header.Set("Retry-After", "10")
		return resp, nil
	})
	c.Now = func() time.Time { return time.UnixMilli(100) }
	r := testRequest("html")
	r.Gate = g
	if out, err := c.Get(ctx, r); !errors.Is(err, store.ErrInvalid) || out.Sent {
		t.Fatal("Gate вместе с Authorize", out, err)
	}
	r.Authorize, r.Gate = nil, nil
	if out, err := c.Get(ctx, r); !errors.Is(err, store.ErrInvalid) || out.Sent {
		t.Fatal("нет допуска", out, err)
	}
	c.Store = nil
	r.Gate = g
	r.URL = "https://habr.com/ru/articles/2/"
	if out, err := c.Get(ctx, r); !errors.Is(err, ErrUnsafe) || out.Sent || g.reserves != 0 {
		t.Fatal("чужая статья", out, err)
	}
	r.URL = r.Address.URL
	g.err = store.ErrLease
	if out, err := c.Get(ctx, r); !errors.Is(err, store.ErrLease) || out.Sent || calls != 0 {
		t.Fatal("отказ в допуске", out, err)
	}
	g.err = nil
	if out, err := c.Get(ctx, r); !errors.Is(err, context.Canceled) || !out.Sent || g.until != 10100 {
		t.Fatal("потерян 429 после отмены", out, err, g.until)
	}
	deadline, ok := g.extendCtx.Deadline()
	if !ok || time.Until(deadline) != 2*time.Second || g.extendCtx.Value(g) != "запрос" || g.extendCtx.Err() != context.Canceled {
		t.Fatal("неверный контекст Extend", deadline, g.extendCtx.Err())
	}
	if out, err := c.Get(t.Context(), r); err != nil || out.Sent || out.Until != 10100 || calls != 1 || g.reserves != 3 {
		t.Fatal("пауза", out, err)
	}
}
