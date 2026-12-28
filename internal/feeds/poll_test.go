package feeds

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jtprogru/afterlink/internal/httpclient"
	"github.com/jtprogru/afterlink/internal/logging"
	"github.com/jtprogru/afterlink/internal/store"
)

type fakeFeed struct {
	now      int64
	requests []*http.Request
	headers  http.Header
	status   int
	body     string
	before   func()
	store    *subscriptionStore
}

func (f *fakeFeed) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method != http.MethodGet || r.URL.String() != f.store.lease.URL {
		return nil, errors.New("неожиданный запрос ленты")
	}
	f.store.calls = append(f.store.calls, "GET")
	f.requests = append(f.requests, r)
	if f.before != nil {
		f.before()
	}
	h := f.headers.Clone()
	h.Set("Content-Type", "application/xml")
	return &http.Response{StatusCode: f.status, Header: h, ContentLength: -1, Body: io.NopCloser(strings.NewReader(f.body))}, nil
}

func (f *fakeFeed) client() *httpclient.Client {
	return &httpclient.Client{Transport: f, Policy: httpclient.DefaultPolicy(), Now: func() time.Time { return time.UnixMilli(f.now) }, Random: func(a, b int64) int64 { return a }}
}

func sectionFeed() (*subscriptionStore, *fakeFeed) {
	s, f := subscription()
	raw := rule().FeedURL
	s.lease = store.FeedLease{ID: 1, Revision: 2, Token: "lease", URL: raw, Host: "news.example", URLDigest: Digest(raw), Interval: 1_800_000,
		Scopes: []store.FeedScope{{ID: 7, Host: "habr.com", PathPrefix: "/ru/", EnabledAt: f.now}}}
	return s, f
}

func (s *subscriptionStore) checkCalls(t *testing.T, want string) {
	t.Helper()
	if got := strings.Join(s.calls, " "); got != want {
		t.Fatalf("вызовы: %s, нужно: %s", got, want)
	}
	s.calls = nil
}

func (f *fakeFeed) poll(t *testing.T) store.FeedIssue {
	t.Helper()
	s := f.store
	s.accepted = nil
	must(t, PollDue(t.Context(), s, f.client(), io.Discard))
	s.checkCalls(t, "due claim reserve GET accept")
	if s.claimID != s.lease.ID || s.revision != 0 || s.accepted == nil {
		t.Fatal("не принят выпуск при автоматическом опросе")
	}
	return *s.accepted
}

func rss(links ...string) string {
	var b strings.Builder
	b.WriteString(rssHead)
	for _, link := range links {
		b.WriteString(`<item><title>X</title><link>` + link + `</link></item>`)
	}
	return b.String() + rssTail
}

const habr = "https://habr.com/ru/articles/"

func TestPrimeThenDiscover(t *testing.T) {
	s, f := sectionFeed()
	s.lease.Scopes[0].Priming = true
	f.body = rss(habr + "40/")
	first := f.poll(t)
	if len(first.Candidates) != 1 || !slices.Equal(first.Candidates[0].Matches, s.lease.Scopes) || first.Candidates[0].Identity != "article:habr.com:40" {
		t.Fatal("для границы нужны ссылка и ожидающая подписка", first)
	}
	s.lease.Scopes[0].Priming = false
	f.now += s.lease.Interval
	f.body = rss(habr+"41/", habr+"42/", habr+"42/?v=2", "https://blog.example/team/x")
	i := f.poll(t)
	if i.Read != 4 || i.Outside != 1 || len(i.Candidates) != 3 || i.Candidates[0].Identity != "article:habr.com:41" || i.Candidates[1].Key != i.Candidates[2].Key {
		t.Fatal("неверный отбор или разные ключи одной статьи", i)
	}
	for _, c := range i.Candidates {
		if !slices.Equal(c.Matches, s.lease.Scopes) || c.ValidateIdentity() != nil {
			t.Fatal("потерян ключ статьи или область отбора", c)
		}
	}
}

func TestTwoFeedsOneDecision(t *testing.T) {
	item := `<item><link>` + habr + `42/</link><guid>first</guid></item>`
	alias := `<item><link>https://habr.com/ru/companies/example/articles/42/?from=feed</link><guid>second</guid></item>`
	for _, tc := range []struct {
		id        int64
		hub, body string
		keys      []string
	}{
		{1, "devops", item + alias, []string{"guid:first", "guid:second"}},
		{2, "development", alias, []string{"guid:second"}},
		{1, "devops", strings.Replace(item, "first", "third", 1), []string{"guid:third"}},
	} {
		s, f := sectionFeed()
		s.lease.ID, s.lease.Scopes[0].ID = tc.id, 10+tc.id
		s.lease.URL = "https://habr.com/rss?hub=" + tc.hub
		s.lease.Host, s.lease.URLDigest = "habr.com", Digest(s.lease.URL)
		f.body = rssHead + tc.body + rssTail
		i := f.poll(t)
		if len(i.Candidates) != len(tc.keys) {
			t.Fatal(i)
		}
		for j, c := range i.Candidates {
			if c.Identity != "article:habr.com:42" || c.Key != tc.keys[j] || !slices.Equal(c.Matches, s.lease.Scopes) {
				t.Fatal("потеряна общая идентичность, ключ или подписка", c)
			}
		}
	}
}

func TestPollDueOnly(t *testing.T) {
	s, f := sectionFeed()
	const date = "Wed, 21 Oct 2015 07:28:00 GMT"
	f.headers.Set("ETag", `"1"`)
	f.headers.Set("Last-Modified", date)
	i := f.poll(t)
	if i.ETag != `"1"` || i.Modified != date {
		t.Fatal("не переданы валидаторы выпуска", i)
	}
	s.idle = true
	f.now += 10000
	must(t, PollDue(t.Context(), s, f.client(), io.Discard))
	s.checkCalls(t, "due")
	s.idle = false
	s.lease.ETag, s.lease.Modified = i.ETag, i.Modified
	f.headers, f.status = http.Header{}, 304
	f.now += s.lease.Interval
	i = f.poll(t)
	if h := f.requests[1].Header; h.Get("If-None-Match") != `"1"` || h.Get("If-Modified-Since") != date || i.Format != "" || i.ETag != `"1"` || i.Modified != date {
		t.Fatal("после 304 потеряны условия", h, i)
	}
	f.status = 200
	f.now += s.lease.Interval
	i = f.poll(t)
	s.lease.ETag, s.lease.Modified = i.ETag, i.Modified
	f.now += s.lease.Interval
	f.poll(t)
	if h := f.requests[3].Header; h.Get("If-None-Match") != "" || h.Get("If-Modified-Since") != "" {
		t.Fatal("после 200 остались прежние валидаторы", h)
	}
}

func TestNewSubscriberForces200(t *testing.T) {
	s, f := sectionFeed()
	s.lease.ETag = `"1"`
	s.lease.Scopes = append(s.lease.Scopes, store.FeedScope{ID: 8, Host: "habr.com", PathPrefix: "/ru/", Priming: true})
	f.body = rss(habr + "42/")
	i := f.poll(t)
	if f.requests[0].Header.Get("If-None-Match") != "" || len(i.Candidates) != 1 || !slices.Equal(i.Candidates[0].Matches, s.lease.Scopes) {
		t.Fatal("ожидался полный выпуск для действующей и новой подписок", i)
	}
}

func TestPollLeaseFence(t *testing.T) {
	s, f := sectionFeed()
	f.headers.Set("ETag", `"old"`)
	f.before = func() { s.acceptErr = store.ErrLease }
	var out strings.Builder
	must(t, PollDue(t.Context(), s, f.client(), &out))
	s.checkCalls(t, "due claim reserve GET accept release")
	if !s.released || s.accepted != nil || !strings.Contains(out.String(), "результат устарел") {
		t.Fatal("старый ответ принят за новый", out.String())
	}
}

func pollLog(ctx context.Context) (context.Context, *bytes.Buffer) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	return logging.WithLogger(ctx, logger.With("request_id", "r1")), &buf
}

func pollEvent(t *testing.T, buf *bytes.Buffer, name string) map[string]any {
	t.Helper()
	if strings.Contains(buf.String(), "secret") || strings.Contains(buf.String(), "marker") || strings.Contains(buf.String(), "example") || strings.Contains(buf.String(), "habr.com") {
		t.Fatal("утечка данных ленты")
	}
	var found map[string]any
	for line := range bytes.Lines(buf.Bytes()) {
		var event map[string]any
		must(t, json.Unmarshal(line, &event))
		if event["event"] != name {
			continue
		}
		if found != nil || event["request_id"] != "r1" || bytes.Count(line, []byte(`"request_id":`)) != 1 || bytes.Count(line, []byte(`"component":`)) != 1 {
			t.Fatal("повтор события или потеря связи с запросом", name)
		}
		if name == "feed.checked" || name == "outbound.request" {
			if event["feed_id"] != 1.0 || bytes.Count(line, []byte(`"feed_id":`)) != 1 {
				t.Fatal("нет однозначной связи с лентой", name)
			}
		}
		found = event
	}
	if found == nil {
		t.Fatal("нет события", name)
	}
	return found
}

func TestPollDueEvents(t *testing.T) {
	s, f := sectionFeed()
	ctx, log := pollLog(logging.WithWorkerStats(t.Context()))
	f.headers.Set("ETag", `"secret"`)
	poll := func() string {
		t.Helper()
		log.Reset()
		var out bytes.Buffer
		must(t, PollDue(ctx, s, f.client(), &out))
		return out.String()
	}
	s.summary, s.next = &store.FeedSummary{Scoped: true}, 1_900_000
	const empty = "Записей: 0; повторы: 0; неверные: 0; неподдерживаемая база: 0; вне области: 0; нет адаптера: 0; граница: 0; старые: 0; новые: 0; в библиотеке: 0; связи: 0"
	if poll() != "Лента 1: "+empty+"; срок: 1970-01-01T00:31:40Z\nЛент: 1; ошибок: 0\n" {
		t.Fatal("изменился отчёт 200")
	}
	e := pollEvent(t, log, "feed.checked")
	if e["component"] != "feeds" || e["trigger"] != "automatic" || e["level"] != "INFO" || e["outcome"] != "accepted" || e["read"] != 0.0 || e["baseline"] != 0.0 || e["http_status"] != 200.0 || e["next_at"] != deadline(s.next) {
		t.Fatal("неверный итог пустого выпуска", e)
	}
	pollEvent(t, log, "outbound.request")
	s.idle = true
	poll()
	if pollEvent(t, log, "feeds.cycle")["level"] != "DEBUG" || strings.Contains(log.String(), "feed.checked") {
		t.Fatal("пустой обход")
	}
	s.idle, s.lease.ETag, s.summary = false, s.accepted.ETag, nil
	f.status, f.now, s.next = 304, s.next, 3_700_000
	if poll() != "Лента 1: 304: без изменений; срок: 1970-01-01T01:01:40Z\nЛент: 1; ошибок: 0\n" {
		t.Fatal("изменился отчёт 304")
	}
	e = pollEvent(t, log, "feed.checked")
	cycle := pollEvent(t, log, "feeds.cycle")
	if e["level"] != "DEBUG" || e["outcome"] != "not_modified" || e["read"] != nil || e["http_status"] != 304.0 || cycle["level"] != "INFO" || cycle["not_modified"] != 1.0 {
		t.Fatal("неверное событие 304", e, cycle)
	}
	f.status, f.now, f.body = 200, s.next, rss(habr+"42/", habr+"42/", "https://example.org/outside")
	s.summary = &store.FeedSummary{Scoped: true, Read: 3, Added: 1, Duplicates: 1, Links: 1, Outside: 1}
	poll()
	s.checkCalls(t, "due claim reserve GET accept due due claim reserve GET accept due claim reserve GET accept")
	e = pollEvent(t, log, "feed.checked")
	if e["read"] != 3.0 || e["added"] != 1.0 || e["duplicates"] != 1.0 || e["links"] != 1.0 || e["outside"] != 1.0 {
		t.Fatal("счётчики выпуска", e)
	}
	logging.Stats(ctx).Report(ctx, false)
	if pollEvent(t, log, "worker.summary")["feeds_checked"] != 3.0 {
		t.Fatal("счётчик проверок")
	}
}

func TestFeedErrorsArePrivate(t *testing.T) {
	s, f := sectionFeed()
	s.next = 1_900_000
	f.body = rssHead + `<item><title>secret</title></item>` + rssTail
	var out bytes.Buffer
	logged, log := pollLog(t.Context())
	err := PollDue(logged, s, f.client(), &out)
	s.checkCalls(t, "due claim reserve GET fail")
	e := pollEvent(t, log, "feed.checked")
	if !errors.Is(err, ErrPollFailed) || e["level"] != "WARN" || e["outcome"] != "retry_wait" || e["next_at"] != deadline(s.next) || pollEvent(t, log, "feeds.cycle")["retry_wait"] != 1.0 {
		t.Fatal("неверный итог ошибки издателя", e)
	}
	if strings.Contains(out.String()+err.Error()+s.failure, "secret") || strings.Contains(out.String(), "example") {
		t.Fatal(err, out.String())
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if !errors.Is(PollDue(ctx, s, f.client(), io.Discard), context.Canceled) || len(f.requests) != 1 {
		t.Fatal("опрос после отмены")
	}
}
