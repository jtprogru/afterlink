package feeds

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jtprogru/afterlink/internal/store"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func rule() store.SourceInput {
	return store.SourceInput{Name: "Инфраструктура", HomeURL: "https://blog.example/team/", Host: "blog.example", PathPrefix: "/team/", FeedURL: "https://news.example/atom?lang=ru", IntervalMinutes: 30}
}

type sourceUpdate struct {
	id, revision int64
	input        store.SourceInput
	now          int64
}

type feedAttachment struct {
	id, revision int64
	url          string
	interval     int
}

type sourceStore struct {
	registered []store.SourceInput
	updates    []sourceUpdate
	updateErr  error
	attached   []feedAttachment
	rules      []store.SourceRule
	limits     map[string]int64
	reads      int
	limitTimes []int64
}

func (s *sourceStore) RegisterSource(_ context.Context, in store.SourceInput) (int64, error) {
	s.registered = append(s.registered, in)
	return 7, nil
}

func (s *sourceStore) UpdateSource(_ context.Context, id, revision int64, in store.SourceInput, now int64) error {
	s.updates = append(s.updates, sourceUpdate{id, revision, in, now})
	return s.updateErr
}

func (s *sourceStore) AttachFeed(_ context.Context, id, revision int64, raw string, interval int) error {
	s.attached = append(s.attached, feedAttachment{id, revision, raw, interval})
	return nil
}

func (s *sourceStore) SourceRules(context.Context) ([]store.SourceRule, error) {
	s.reads++
	return s.rules, nil
}

func (s *sourceStore) FeedRateLimits(_ context.Context, now int64) (map[string]int64, error) {
	s.limitTimes = append(s.limitTimes, now)
	return s.limits, nil
}

func TestManualScopes(t *testing.T) {
	ctx := t.Context()
	s := &sourceStore{}
	a := rule()
	a.IntervalMinutes = 0
	id, err := CreateSource(ctx, s, a, 1)
	must(t, err)
	if id != 7 {
		t.Fatal("потерян ID источника", id)
	}
	a = rule()
	a.Name = "Другая"
	must(t, EditSource(ctx, s, id, 1, a, 2))
	s.updateErr = store.ErrConflict
	if !errors.Is(EditSource(ctx, s, id, 1, a, 2), store.ErrConflict) {
		t.Fatal("потерян конфликт ревизии")
	}
	edit := sourceUpdate{id, 1, a, 2}
	a.PathPrefix = "/team-two/"
	second := a
	a.FeedURL = "https://NEWS.example/atom?lang=ru"
	_, err = CreateSource(ctx, s, a, 2)
	must(t, err)
	a.FeedURL += "&a=1"
	_, err = CreateSource(ctx, s, a, 2)
	must(t, err)
	third := second
	third.FeedURL += "&a=1"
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
	if !slices.Equal(s.registered, []store.SourceInput{rule(), second, third}) || !slices.Equal(s.updates, []sourceUpdate{edit, edit}) || len(s.attached) != 0 {
		t.Fatal("неверные правила или лишняя запись", s)
	}
}

type scopeFeeds struct {
	*subscriptionStore
	invalid store.FeedLease
}

func (s *scopeFeeds) DueFeeds(context.Context, int64) ([]int64, error) {
	return []int64{s.invalid.ID, s.lease.ID}, nil
}

func (s *scopeFeeds) ClaimFeed(_ context.Context, id, _ int64, _ func() time.Time, _ time.Duration, _ int) (store.FeedLease, error) {
	switch id {
	case s.invalid.ID:
		return s.invalid, nil
	case s.lease.ID:
		return s.lease, nil
	default:
		return store.FeedLease{}, store.ErrInvalid
	}
}

func TestInvalidFeedDoesNotHideOtherSubscriptions(t *testing.T) {
	ctx := t.Context()
	s, f := subscription()
	a := rule()
	s.lease = store.FeedLease{
		ID: 1, Token: "valid", URL: a.FeedURL, Host: "news.example", URLDigest: Digest(a.FeedURL),
		Scopes: []store.FeedScope{{ID: 1, Host: a.Host, PathPrefix: a.PathPrefix, Priming: true}},
	}
	const raw = "https://localhost/private-marker/rss"
	bad := store.FeedLease{
		ID: 2, Token: "invalid", URL: raw, Host: "localhost", URLDigest: Digest(raw),
		Scopes: []store.FeedScope{{ID: 2, Host: a.Host, PathPrefix: a.PathPrefix, Priming: true}},
	}
	var out strings.Builder
	err := PollDue(ctx, &scopeFeeds{s, bad}, f.client(), &out)
	s.checkCalls(t, "fail reserve GET accept")
	if !errors.Is(err, ErrPollFailed) || !s.blocked || s.failedLease.ID != bad.ID || s.failedLease.Token != bad.Token || strings.Contains(out.String()+s.failure, "private-marker") {
		t.Fatal("небезопасный адрес не заблокирован или попал в диагностику", err)
	}
	if len(f.requests) != 1 || f.requests[0].URL.String() != a.FeedURL || s.accepted == nil {
		t.Fatal("ожидался один запрос исправной ленты и приём выпуска")
	}
	a.FeedURL = ""
	sources := &sourceStore{rules: []store.SourceRule{
		{SourceInput: a, Subscriptions: []store.Subscription{{FeedID: s.lease.ID, URL: s.lease.URL, State: "active"}}},
		{SourceInput: a, Subscriptions: []store.Subscription{{FeedID: bad.ID, URL: raw, State: "priming", Blocked: s.failure}}},
	}}
	rules, err := SourceRules(ctx, sources, f.now)
	must(t, err)
	if len(rules) != 2 || rules[0].Subscriptions[0].URL != "news.example" || rules[1].Subscriptions[0].Blocked == "" || rules[1].Subscriptions[0].URL != "Недопустимый адрес ленты" {
		t.Fatal("недоступна диагностика одной ленты")
	}
}

func TestSubscriptionLifecycle(t *testing.T) {
	ctx := t.Context()
	s := &sourceStore{}
	initial := rule()
	initial.FeedURL = ""
	id, err := CreateSource(ctx, s, initial, 1)
	must(t, err)
	must(t, AttachFeed(ctx, s, id, 1, "https://NEWS.example/atom?lang=ru", 30))
	edited := initial
	edited.Host, edited.PathPrefix = "BLOG.example", "/new/"
	must(t, EditSource(ctx, s, id, 2, edited, 10))
	edited.Host = "blog.example"
	states := []struct{ state, host string }{
		{"active", "other.example"}, {"priming", edited.Host},
		{"paused", "paused.example"}, {"retired", "retired.example"},
	}
	s.limits = map[string]int64{"news.example": 20, "blog.example": 30, "paused.example": 40, "retired.example": 50}
	for _, tc := range states {
		in := edited
		in.Host = tc.host
		s.rules = append(s.rules, store.SourceRule{SourceInput: in, Subscriptions: []store.Subscription{{FeedID: 1, State: tc.state, URL: rule().FeedURL}}})
	}
	rules, err := SourceRules(ctx, s, 12)
	must(t, err)
	if !slices.Equal(s.registered, []store.SourceInput{initial}) || !slices.Equal(s.attached, []feedAttachment{{7, 1, rule().FeedURL, 30}}) || !slices.Equal(s.updates, []sourceUpdate{{7, 2, edited, 10}}) {
		t.Fatal("неверное подключение или изменение области отбора", s)
	}
	if len(rules) != len(states) || s.reads != 1 || !slices.Equal(s.limitTimes, []int64{12}) {
		t.Fatal("неверное чтение правил и пауз", s)
	}
	for i, tc := range states {
		sub := rules[i].Subscriptions[0]
		if sub.State != tc.state || sub.URL != "news.example" || sub.RateLimitedUntil != 30 {
			t.Fatal("состояние подписки или общая пауза", tc.state, sub)
		}
	}
}

func TestFeedRootURL(t *testing.T) {
	if _, err := normalizeFeed("https://news.example?"+strings.Repeat("q", 8192-len("https://news.example?")), 30); err == nil {
		t.Fatal("слишком длинный URL после нормализации")
	}
	for _, path := range []string{"", "/"} {
		raw, err := normalizeFeed("https://NEWS.example"+path+"?z=1&z=2&a=ru%2Fen", 30)
		must(t, err)
		if raw != "https://news.example/?z=1&z=2&a=ru%2Fen" {
			t.Fatal("изменился корневой путь или параметры", raw)
		}
	}
}
