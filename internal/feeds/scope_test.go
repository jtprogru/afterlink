package feeds

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jtprogru/afterlink/internal/store"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func fresh(t *testing.T) *store.Store {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	must(t, err)
	dir = filepath.Join(dir, "library")
	must(t, os.Mkdir(dir, 0700))
	must(t, store.Init(t.Context(), dir))
	return openStore(t, dir)
}

func openStore(t *testing.T, dir string) *store.Store {
	s, err := store.Open(t.Context(), dir, false)
	must(t, err)
	t.Cleanup(func() { must(t, s.Close()) })
	return s
}

func number(t *testing.T, s *store.Store, q string) int64 {
	t.Helper()
	var n int64
	must(t, s.DB.QueryRow(q).Scan(&n))
	return n
}

func rule() store.SourceInput {
	return store.SourceInput{Name: "Инфраструктура", HomeURL: "https://blog.example/team/", Host: "blog.example", PathPrefix: "/team/", FeedURL: "https://news.example/atom?lang=ru", IntervalMinutes: 30}
}

func TestManualScopes(t *testing.T) {
	ctx := t.Context()
	s := fresh(t)
	a := rule()
	id, err := CreateSource(ctx, s, a, 1)
	must(t, err)
	a.Name = "Другая"
	must(t, EditSource(ctx, s, id, 1, a, 2))
	if !errors.Is(EditSource(ctx, s, id, 1, a, 2), store.ErrConflict) {
		t.Fatal("stale revision")
	}
	a.PathPrefix = "/team-two/"
	a.FeedURL = "https://NEWS.example/atom?lang=ru"
	_, err = CreateSource(ctx, s, a, 2)
	must(t, err)
	if number(t, s, `select count(*) from subscriptions where state='paused'`) != 2 || number(t, s, `select count(*) from feeds`) != 1 {
		t.Fatal("duplicate URL")
	}
	a.FeedURL += "&a=1"
	_, err = CreateSource(ctx, s, a, 2)
	must(t, err)
	if number(t, s, `select count(*) from feeds`) != 2 {
		t.Fatal("lost query")
	}
	for _, path := range []string{"", "//", "/%252e%252e/", "/../", "/a%2fb", "/a\\b", "/a?b", "/a%xx", "/./", "/%2a/"} {
		a.PathPrefix = path
		if _, err := CreateSource(ctx, s, a, 3); !errors.Is(err, store.ErrInvalid) {
			t.Error(path, err)
		}
	}
	for _, raw := range []string{"http://news.example/a", "https://localhost/a", "https://news.example:443/a", "https://news.example/a#b", "https://user@news.example/a", "https://news.example/a?access_token=X", "https://127.0.0.1/"} {
		a := rule()
		a.FeedURL = raw
		if _, err := CreateSource(ctx, s, a, 3); !errors.Is(err, store.ErrInvalid) {
			t.Error(raw, err)
		}
	}
}

func TestInvalidFeedDoesNotHideOtherSubscriptions(t *testing.T) {
	s := fresh(t)
	a := rule()
	enable(t, s, a, 100000)
	_, err := s.Writer.Exec(`UPDATE feeds SET url='https://localhost/private-marker/rss'`)
	must(t, err)
	enable(t, s, a, 100000)
	f := &fakeFeed{now: 100000, status: 200, headers: http.Header{}, body: rss()}
	var out strings.Builder
	if !errors.Is(PollDue(t.Context(), s, f.client(s), &out), ErrPollFailed) || strings.Contains(out.String(), "private-marker") || len(f.requests) != 1 || f.requests[0].URL.String() != a.FeedURL {
		t.Fatal("ошибка адреса не изолирована")
	}
	rules, err := SourceRules(t.Context(), s, f.now)
	must(t, err)
	if len(rules) != 2 || rules[0].Subscriptions[0].URL != "news.example" || rules[1].Subscriptions[0].Blocked == "" || strings.Contains(rules[1].Subscriptions[0].URL, "private-marker") {
		t.Fatal("недоступна диагностика одной ленты")
	}
}

func TestSubscriptionLifecycle(t *testing.T) {
	ctx := t.Context()
	s := fresh(t)
	a := rule()
	id, err := CreateSource(ctx, s, a, 1)
	must(t, err)
	rev := func() int64 { return number(t, s, `select revision from feeds`) }
	for _, action := range []string{"enable", "pause", "enable"} {
		r := rev()
		must(t, s.ChangeSubscription(ctx, 1, r, action, 4))
		if rev() != r+1 {
			t.Fatal("revision")
		}
	}
	r := rev()
	a.PathPrefix = "/new/"
	must(t, EditSource(ctx, s, id, 1, a, 10))
	if rev() != r+1 || number(t, s, `select enabled_at from subscriptions where state='priming'`) != 10 {
		t.Fatal("no new boundary")
	}
	must(t, s.ChangeSubscription(ctx, 1, rev(), "retire", 12))
	if number(t, s, `select count(*) from subscriptions where state='retired'`) != 1 {
		t.Fatal("lost history")
	}
}

func TestFeedRootURL(t *testing.T) {
	s := fresh(t)
	a := rule()
	if _, err := normalizeFeed("https://news.example?"+strings.Repeat("q", 8192-len("https://news.example?")), 30); err == nil {
		t.Fatal("overlong after normalization")
	}
	for _, path := range []string{"", "/"} {
		a.FeedURL = "https://NEWS.example" + path + "?z=1&z=2&a=ru%2Fen"
		_, err := CreateSource(t.Context(), s, a, 1)
		must(t, err)
	}
	if number(t, s, "select count(*) from feeds") != 1 || number(t, s, `select count(*) from feeds where url='https://news.example/?z=1&z=2&a=ru%2Fen'`) != 1 {
		t.Fatal("root duplicated or query changed")
	}
}
