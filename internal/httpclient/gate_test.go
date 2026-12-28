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
	t                     *testing.T
	groups                []string
	now, until            int64
	reserveErr, extendErr error
	reserves              int
	extendCtx             context.Context
	extendedUntil         int64
}

func newTestGate(t *testing.T, groups ...string) *testGate {
	return &testGate{t: t, groups: groups, now: 100000}
}

func (g *testGate) Reserve(ctx context.Context, groups []string, clock func() int64, spacing int64) (int64, error) {
	g.t.Helper()
	now := clock()
	if ctx.Err() != nil || !slices.Equal(groups, g.groups) || now != g.now || spacing != 4200 {
		g.t.Fatal("Reserve", groups, now, spacing, ctx.Err())
	}
	g.reserves++
	return g.until, g.reserveErr
}

func (g *testGate) Extend(ctx context.Context, groups []string, until int64) error {
	g.t.Helper()
	if ctx.Err() != nil || !slices.Equal(groups, g.groups) || g.extendCtx != nil || until <= 0 {
		g.t.Fatal("Extend", groups, until, ctx.Err())
	}
	g.extendCtx = ctx
	g.extendedUntil = until
	return g.extendErr
}

func (g *testGate) check(reserves int, extendedUntil int64) {
	g.t.Helper()
	if g.reserves != reserves || g.extendedUntil != extendedUntil {
		g.t.Fatalf("Reserve: %d, ожидалось %d; Extend до %d, ожидалось %d", g.reserves, reserves, g.extendedUntil, extendedUntil)
	}
}

func TestBlogRequest(t *testing.T) {
	g := newTestGate(t, "habr.com")
	body := `<a href="/blog.rss" title="RSS">RSS</a>`
	status := 200
	c := testClient(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != "https://habr.com/blog" || r.Header.Get("Accept") != "text/html" || r.Header.Get("If-None-Match") != "" {
			t.Fatal("лишние реквизиты или неожиданный запрос")
		}
		return response(status, "text/html", body), nil
	})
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
	g.check(1, 0)
	body = strings.Repeat("x", (2<<20)+1)
	if _, err := c.Get(t.Context(), r); !errors.Is(err, ErrResponse) {
		t.Fatal("лимит HTML", err)
	}
	status = 302
	if out, err := c.Get(t.Context(), r); err != nil || out.Status != 302 || len(out.Body) != 0 || out.Headers != nil {
		t.Fatal("переход", err)
	}
	g.check(3, 0)
}

func TestGetGate(t *testing.T) {
	synctest.Test(t, testGetGate)
}

func testGetGate(t *testing.T) {
	g := newTestGate(t, "habr.com")
	ctx, cancel := context.WithCancel(context.WithValue(t.Context(), g, "запрос"))
	defer cancel()
	calls := 0
	c := testClient(func(*http.Request) (*http.Response, error) {
		g.check(2, 0)
		calls++
		cancel()
		resp := response(429, "text/plain", "")
		resp.Header.Set("Retry-After", "10")
		return resp, nil
	})
	r := testRequest("html", g)
	r.Authorize = store.FeedLease{}.Authorize
	if out, err := c.Get(ctx, r); !errors.Is(err, store.ErrInvalid) || out.Sent {
		t.Fatal("Gate вместе с Authorize", out, err)
	}
	r.Authorize, r.Gate = nil, nil
	if out, err := c.Get(ctx, r); !errors.Is(err, store.ErrInvalid) || out.Sent {
		t.Fatal("нет допуска", out, err)
	}
	r.Gate = g
	r.URL = "https://habr.com/ru/articles/2/"
	if out, err := c.Get(ctx, r); !errors.Is(err, ErrUnsafe) || out.Sent {
		t.Fatal("чужая статья", out, err)
	}
	g.check(0, 0)
	r.URL = r.Address.URL
	g.reserveErr = store.ErrLease
	if out, err := c.Get(ctx, r); !errors.Is(err, store.ErrLease) || out.Sent || calls != 0 {
		t.Fatal("отказ в допуске", out, err)
	}
	g.check(1, 0)
	g.reserveErr = nil
	if out, err := c.Get(ctx, r); !errors.Is(err, context.Canceled) || !out.Sent || out.Status != 429 || !out.Temporary || out.RetryAt != 110000 {
		t.Fatal("потерян 429 после отмены", out, err)
	}
	g.check(2, 110000)
	deadline, ok := g.extendCtx.Deadline()
	if !ok || time.Until(deadline) != 2*time.Second || g.extendCtx.Value(g) != "запрос" || g.extendCtx.Err() != context.Canceled {
		t.Fatal("неверный контекст Extend", deadline, g.extendCtx.Err())
	}
	g.until = 110000
	if out, err := c.Get(t.Context(), r); err != nil || out.Sent || out.Until != 110000 || calls != 1 {
		t.Fatal("пауза", out, err)
	}
	g.check(3, 110000)
}
