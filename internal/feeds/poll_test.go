package feeds

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jtprogru/afterlink/internal/httpclient"
	"github.com/jtprogru/afterlink/internal/logging"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

type fakeFeed struct {
	now      int64
	requests []*http.Request
	headers  http.Header
	status   int
	body     string
	before   func()
}

func (f *fakeFeed) RoundTrip(r *http.Request) (*http.Response, error) {
	f.requests = append(f.requests, r)
	if f.before != nil {
		f.before()
	}
	h := f.headers.Clone()
	h.Set("Content-Type", "application/xml")
	return &http.Response{StatusCode: f.status, Header: h, ContentLength: -1, Body: io.NopCloser(strings.NewReader(f.body))}, nil
}

func (f *fakeFeed) client(s *store.Store) *httpclient.Client {
	return &httpclient.Client{Store: s, Transport: f, Policy: httpclient.DefaultPolicy(), Now: func() time.Time { return time.UnixMilli(f.now) }, Random: func(a, b int64) int64 { return a }}
}

func enable(t *testing.T, s *store.Store, in store.SourceInput, now int64) {
	t.Helper()
	_, err := CreateSource(t.Context(), s, in, now)
	must(t, err)
	must(t, s.ChangeSubscription(t.Context(), number(t, s, `select max(subscription_id) from subscriptions`), number(t, s, `select revision from feeds join subscriptions using(feed_id) order by subscription_id desc limit 1`), "enable", now))
}

func setup(t *testing.T) (*store.Store, *fakeFeed) {
	t.Helper()
	s := fresh(t)
	a := rule()
	a.Host = "habr.com"
	a.PathPrefix = "/ru/"
	enable(t, s, a, 100000)
	return s, &fakeFeed{now: 100000, status: 200, body: rssHead + rssTail, headers: http.Header{}}
}

func (f *fakeFeed) poll(t *testing.T, s *store.Store) string {
	t.Helper()
	var out bytes.Buffer
	must(t, PollDue(t.Context(), s, f.client(s), &out))
	return out.String()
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
	ctx := t.Context()
	s, f := setup(t)
	a, err := source.Resolve(habr + "41/")
	must(t, err)
	_, _, err = s.AddArticle(ctx, a, 0)
	must(t, err)
	f.body = rss(habr + "40/")
	f.poll(t, s)
	if number(t, s, "select count(*) from discoveries") != 0 {
		t.Fatal("backfill")
	}
	f.now += 1800000
	f.body = rss(habr+"41/", habr+"42/", habr+"42/?v=2", "https://blog.example/team/x")
	out := f.poll(t, s)
	if number(t, s, "select count(*) from discoveries") != 2 || number(t, s, "select count(*) from discoveries where article_id is not null") != 1 || number(t, s, `select count(*) from articles where title=''`) != 1 {
		t.Fatal(out)
	}
	id := number(t, s, "select discovery_id from discoveries where article_id is null")
	must(t, s.DecideDiscovery(ctx, id, "new", "skip", f.now))
	f.now += 1800000
	f.body = rss(habr+"40/", habr+"42/")
	f.poll(t, s)
	if number(t, s, `select count(*) from discoveries where decision='skipped'`) != 1 || number(t, s, `select count(*) from discoveries`) != 2 {
		t.Fatal("redelivery")
	}
	if !errors.Is(s.DecideDiscovery(ctx, id, "new", "save", f.now), store.ErrConflict) {
		t.Fatal("stale decision")
	}
	must(t, s.DecideDiscovery(ctx, id, "skipped", "restore", f.now))
	for range 2 {
		must(t, s.DecideDiscovery(ctx, id, "new", "save", f.now))
	}
	if number(t, s, `select seq from articles where origin='inbox' and status='waiting'`) != 2 || number(t, s, `select count(*) from jobs`) != 0 {
		t.Fatal("wrong save")
	}
}

func TestTwoFeedsOneDecision(t *testing.T) {
	s := fresh(t)
	f := &fakeFeed{now: 100000, status: 200, headers: http.Header{}, body: rss()}
	for _, hub := range []string{"devops", "development"} {
		a := rule()
		a.Host, a.PathPrefix = "habr.com", "/ru/"
		a.FeedURL = "https://habr.com/rss?hub=" + hub
		enable(t, s, a, f.now)
	}
	poll := func(id int64, body string) string {
		t.Helper()
		f.now += 7000
		f.body = body
		var revision int64
		must(t, s.DB.QueryRow(`SELECT revision FROM feeds WHERE feed_id=?`, id).Scan(&revision))
		report, err := PollOne(t.Context(), s, f.client(s), id, revision)
		must(t, err)
		return report
	}
	poll(1, rss())
	poll(2, rss())
	item := `<item><link>` + habr + `42/</link><guid>first</guid></item>`
	alias := `<item><link>https://habr.com/ru/companies/example/articles/42/?from=feed</link><guid>second</guid></item>`
	first := poll(1, rssHead+item+alias+rssTail)
	must(t, s.DecideDiscovery(t.Context(), 1, "new", "skip", f.now))
	poll(2, rssHead+alias+rssTail)
	repeat := poll(1, rssHead+strings.Replace(item, "first", "third", 1)+rssTail)
	if !strings.Contains(first, "связи: 1") || !strings.Contains(repeat, "связи: 0") ||
		number(t, s, `SELECT count(*) FROM feed_keys`) != 4 || number(t, s, `SELECT count(*) FROM discovery_origins`) != 2 ||
		number(t, s, `SELECT last_seen_at FROM discovery_origins WHERE feed_id=1`) != f.now {
		t.Fatal(first, repeat)
	}
	if number(t, s, `SELECT count(*) FROM discoveries WHERE decision='skipped'`) != 1 || number(t, s, `SELECT count(*) FROM articles`) != 0 {
		t.Fatal("повторная доставка изменила решение")
	}
	must(t, s.DecideDiscovery(t.Context(), 1, "skipped", "save", f.now))
	if number(t, s, `SELECT count(*) FROM articles WHERE seq=1 AND origin='inbox'`) != 1 || number(t, s, `SELECT count(*) FROM jobs`) != 0 || len(f.requests) != 5 {
		t.Fatal("ожидалась только одна ссылка без загрузки")
	}
}

func TestSaveDiscoveryAtomic(t *testing.T) {
	s, f := setup(t)
	ctx := t.Context()
	f.poll(t, s)
	f.now += 1800000
	f.body = rss(habr + "42/")
	f.poll(t, s)
	_, err := s.Writer.Exec(`create trigger deny_save before update of decision on discoveries begin select raise(abort,'stop');end`)
	must(t, err)
	if s.DecideDiscovery(ctx, 1, "new", "save", f.now) == nil || number(t, s, `select count(*) from articles`) != 0 {
		t.Fatal("partial save")
	}
	_, err = s.Writer.Exec(`drop trigger deny_save`)
	must(t, err)
	other := openStore(t, s.Dir)
	done := make(chan error, 1)
	go func() { done <- other.DecideDiscovery(ctx, 1, "new", "save", f.now) }()
	a, err := source.Resolve(habr + "42/")
	must(t, err)
	_, _, err = s.AddArticle(ctx, a, f.now)
	must(t, err)
	must(t, <-done)
	if number(t, s, `select count(*) from articles`) != 1 || number(t, s, `select count(*) from discoveries where article_id is not null`) != 1 {
		t.Fatal("race")
	}
}

func TestInboxDoesNotAdvanceBatch(t *testing.T) {
	s, f := setup(t)
	ctx := t.Context()
	must(t, s.EnableSchedule(ctx, store.Schedule{Period: 1, Zone: "UTC", Cap: 1}, f.now))
	f.poll(t, s)
	f.now += 1800000
	f.body = rss(habr+"42/", habr+"43/")
	f.poll(t, s)
	_, err := s.Tick(ctx, f.now)
	must(t, err)
	if number(t, s, "select count(*) from jobs") != 0 {
		t.Fatal("implicit job")
	}
	for _, id := range []int64{1, 2} {
		must(t, s.DecideDiscovery(ctx, id, "new", "save", f.now))
	}
	_, err = s.Tick(ctx, f.now+60000)
	must(t, err)
	if number(t, s, "select count(*) from jobs") != 1 {
		t.Fatal("schedule cap")
	}
}

func TestPollDueOnly(t *testing.T) {
	s, f := setup(t)
	enable(t, s, rule(), f.now)
	a := rule()
	a.FeedURL += "&later=1"
	enable(t, s, a, f.now+10000000)
	a.FeedURL += "&paused=1"
	_, err := CreateSource(t.Context(), s, a, f.now)
	must(t, err)
	f.headers.Set("ETag", `"1"`)
	f.headers.Set("Last-Modified", "Wed, 21 Oct 2015 07:28:00 GMT")
	f.poll(t, s)
	f.now += 10000
	f.poll(t, s)
	if len(f.requests) != 1 {
		t.Fatal(len(f.requests))
	}
	s = openStore(t, s.Dir)
	f.headers = http.Header{}
	f.status = 304
	f.now += 1800000
	f.poll(t, s)
	if len(f.requests) != 2 || f.requests[1].Header.Get("If-None-Match") == "" || f.requests[1].Header.Get("If-Modified-Since") == "" {
		t.Fatal(f.requests)
	}
	f.status = 200
	f.now += 1800000
	f.poll(t, s)
	f.now += 1800000
	f.poll(t, s)
	if len(f.requests) != 4 || f.requests[3].Header.Get("If-None-Match") != "" {
		t.Fatal(f.requests)
	}
}

func TestNewSubscriberForces200(t *testing.T) {
	s, f := setup(t)
	f.headers.Set("ETag", `"1"`)
	f.poll(t, s)
	f.now += 7000
	a := rule()
	a.Host = "habr.com"
	a.PathPrefix = "/ru/"
	enable(t, s, a, f.now)
	f.body = rss(habr + "42/")
	f.poll(t, s)
	if len(f.requests) != 2 || f.requests[1].Header.Get("If-None-Match") != "" || number(t, s, "select count(*) from discovery_origins") != 1 {
		t.Fatal("missing first-only delivery")
	}
}

func TestPollLeaseFence(t *testing.T) {
	s, f := setup(t)
	other := openStore(t, s.Dir)
	f.headers.Set("ETag", `"old"`)
	f.before = func() {
		g := &fakeFeed{status: 200, now: f.now, headers: http.Header{}, body: rssHead + rssTail}
		g.poll(t, other)
		if len(g.requests) != 0 {
			t.Fatal("lease bypass")
		}
		g.now += 1800000
		g.headers.Set("ETag", `"new"`)
		g.poll(t, other)
	}
	_ = PollDue(t.Context(), s, f.client(s), io.Discard)
	if number(t, s, `select count(*) from feeds where etag='"new"'`) != 1 {
		t.Fatal("stale commit")
	}
}

func TestFeedSharesHTTPBudget(t *testing.T) {
	s, f := setup(t)
	f.status = 429
	f.headers.Set("Retry-After", "60")
	if PollDue(t.Context(), s, f.client(s), io.Discard) == nil {
		t.Fatal("429 accepted")
	}
	if number(t, s, `select count(*) from http_limits where reason='rate_limit' and until=160000`) != 2 {
		t.Fatal("limits")
	}
	f.now = 159000
	f.poll(t, s)
	f.now = 160000
	f.status = 200
	f.poll(t, s)
	if len(f.requests) != 2 || number(t, s, "select attempts from feeds") != 0 {
		t.Fatal("failed retry")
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
	s, f := setup(t)
	ctx, log := pollLog(logging.WithWorkerStats(t.Context()))
	f.headers.Set("ETag", `"secret"`)
	poll := func() string {
		t.Helper()
		log.Reset()
		var out bytes.Buffer
		must(t, PollDue(ctx, s, f.client(s), &out))
		return out.String()
	}
	const empty = "Записей: 0; повторы: 0; неверные: 0; неподдерживаемая база: 0; вне области: 0; нет адаптера: 0; граница: 0; старые: 0; новые: 0; в библиотеке: 0; связи: 0"
	if poll() != "Лента 1: "+empty+"; срок: 1970-01-01T00:31:40Z\nЛент: 1; ошибок: 0\n" {
		t.Fatal("изменился отчёт 200")
	}
	var saved string
	must(t, s.DB.QueryRow(`select summary from feeds`).Scan(&saved))
	e := pollEvent(t, log, "feed.checked")
	if saved != empty || e["component"] != "feeds" || e["trigger"] != "automatic" || e["level"] != "INFO" || e["outcome"] != "accepted" || e["read"] != 0.0 || e["baseline"] != 0.0 || e["http_status"] != 200.0 || e["next_at"] != deadline(number(t, s, "select next_poll_at from feeds")) {
		t.Fatal("неверный итог пустого выпуска", e)
	}
	pollEvent(t, log, "outbound.request")
	poll()
	if pollEvent(t, log, "feeds.cycle")["level"] != "DEBUG" || strings.Contains(log.String(), "feed.checked") {
		t.Fatal("пустой обход")
	}
	f.status, f.now = 304, f.now+1800000
	if poll() != "Лента 1: 304: без изменений; срок: 1970-01-01T01:01:40Z\nЛент: 1; ошибок: 0\n" {
		t.Fatal("изменился отчёт 304")
	}
	e = pollEvent(t, log, "feed.checked")
	cycle := pollEvent(t, log, "feeds.cycle")
	if e["level"] != "DEBUG" || e["outcome"] != "not_modified" || e["read"] != nil || e["http_status"] != 304.0 || cycle["level"] != "INFO" || cycle["not_modified"] != 1.0 {
		t.Fatal("неверное событие 304", e, cycle)
	}
	f.status, f.now, f.body = 200, f.now+1800000, rss(habr+"42/", habr+"42/", "https://example.org/outside")
	poll()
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
	s, f := setup(t)
	f.body = rssHead + `<item><title>secret</title></item>` + rssTail
	var out bytes.Buffer
	logged, log := pollLog(t.Context())
	err := PollDue(logged, s, f.client(s), &out)
	e := pollEvent(t, log, "feed.checked")
	if !errors.Is(err, ErrPollFailed) || e["level"] != "WARN" || e["outcome"] != "retry_wait" || e["next_at"] != deadline(number(t, s, "select next_poll_at from feeds")) || pollEvent(t, log, "feeds.cycle")["retry_wait"] != 1.0 {
		t.Fatal("неверный итог ошибки издателя", e)
	}
	if err == nil || strings.Contains(out.String()+err.Error(), "secret") || strings.Contains(out.String(), "example") {
		t.Fatal(err, out.String())
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if PollDue(ctx, s, f.client(s), io.Discard) == nil {
		t.Fatal("cancelled")
	}
}

func TestFeedHostOnlyLink(t *testing.T) {
	s := fresh(t)
	a := rule()
	a.PathPrefix = "/"
	enable(t, s, a, 100000)
	f := &fakeFeed{now: 100000, status: 200, headers: http.Header{}, body: rss()}
	f.poll(t, s)
	f.now += 1800000
	f.body = rss("https://blog.example?ref=one#part")
	f.poll(t, s)
	if number(t, s, `SELECT count(*) FROM discoveries WHERE identity='url:https://blog.example?ref=one'`) != 1 {
		t.Fatal("потерян URL без пути")
	}
}

func TestFeedLinkEligibility(t *testing.T) {
	s, f := setup(t)
	f.poll(t, s)
	f.now += 1800000
	const hub = "https://habr.com/ru/hubs/devops/?ref="
	f.body = rss(hub+"a#x", hub+"a#y", hub+"b", hub+"x%2520", hub+"a&amp;token=private", habr+"42/")
	report := f.poll(t, s)
	if !strings.Contains(report, "нет адаптера: 3") || !strings.Contains(report, "неверные: 2") || len(f.requests) != 2 {
		t.Fatal(report)
	}
	inbox, err := s.Inbox(t.Context(), store.InboxFilter{State: "new", Sort: "seen", Page: 1})
	must(t, err)
	if len(inbox.Items) != 3 || !inbox.Items[0].Supported || inbox.Items[1].URL != hub+"b" || inbox.Items[2].URL != hub+"a" {
		t.Fatal(inbox)
	}
	for _, d := range inbox.Items[1:] {
		if d.Supported || !errors.Is(s.DecideDiscovery(t.Context(), d.ID, "new", "save", f.now), store.ErrInvalid) {
			t.Fatal("сохранена ссылка без адаптера")
		}
		must(t, s.DecideDiscovery(t.Context(), d.ID, "new", "skip", f.now))
	}
}

func TestFeedOnlyRelativeXMLBase(t *testing.T) {
	s, f := setup(t)
	f.body = atomHead + `<entry xml:base="https://other.example/"><link href="/ru/rejected"/></entry></feed>`
	var out bytes.Buffer
	err := PollDue(t.Context(), s, f.client(s), &out)
	if !errors.Is(err, ErrPollFailed) || !strings.Contains(out.String(), "неподдерживаемая база") || number(t, s, `SELECT count(*) FROM subscriptions WHERE baseline_at IS NOT NULL`) != 0 {
		t.Fatal(out.String(), err)
	}
}

func TestFeedXMLBase(t *testing.T) {
	for name, body := range map[string]string{
		"Atom": `<feed xmlns="http://www.w3.org/2005/Atom" xml:base="https://else.example/"><entry><link href="/ru/rejected"/></entry><entry><link href="` + habr + `42/"/></entry></feed>`,
		"RSS":  rssHead + `<item><link xml:base="/other/">/ru/rejected</link></item><item><title xml:base="/other/">ok</title><link>/ru/articles/42/</link></item>` + rssTail,
	} {
		t.Run(name, func(t *testing.T) {
			s := fresh(t)
			a := rule()
			a.FeedURL, a.Host, a.PathPrefix = "https://habr.com/rss", "habr.com", "/ru/"
			enable(t, s, a, 100000)
			f := &fakeFeed{now: 100000, status: 200, headers: http.Header{}, body: rss()}
			f.poll(t, s)
			f.now += 1800000
			f.body = body
			report := f.poll(t, s)
			if !strings.Contains(report, "неподдерживаемая база: 1") || number(t, s, `SELECT count(*) FROM discoveries WHERE identity='article:habr.com:42'`) != 1 || number(t, s, `SELECT count(*) FROM feed_keys`) != 1 {
				t.Fatal(report)
			}
		})
	}
}

func TestFeedBoundary(t *testing.T) {
	base, err := httpclient.ValidateURL("https://blog.example/team/atom")
	must(t, err)
	for _, raw := range []string{"x", "?ref=x", "//else.example/x", "/team/atom#self", "../outside", "a%2fb", "я%2fb", "/тема/%41", "a%252fb", "./a", "//user@blog.example/team/a", "https://blog.example:443/a", "#x", "http://example.org/a", "a%5cb", "a%0db", "a\\b", "hello world", "https://blog.example/../x", "https://blog.example/%2E%2e/x"} {
		if u, err := resolveLink(base, raw); err == nil {
			t.Errorf("unsafe ref %q: %v", raw, u)
		}
	}
	scope := store.FeedScope{Host: "blog.example", PathPrefix: "/team/"}
	for _, raw := range []string{"/team-two/x", "/Team/a", "https://www.blog.example/team/x"} {
		u, err := resolveLink(base, raw)
		must(t, err)
		if matches(scope, u) {
			t.Error(raw)
		}
	}
	u, err := resolveLink(base, "/team/x?q=a%2Fb#one")
	must(t, err)
	if u.String() != "https://blog.example/team/x?q=a%2Fb" || !matches(scope, u) {
		t.Fatal(u)
	}
}

func TestAtomOriginsAndNoBackfill(t *testing.T) {
	s, f := setup(t)
	ctx := t.Context()
	a := rule()
	a.Host = "habr.com"
	a.PathPrefix = "/ru/companies/company/"
	a.Name = "Блог"
	enable(t, s, a, f.now)
	enable(t, s, rule(), f.now)
	f.body = atomHead + `<entry><link href="https://blog.example/team/0"/><id>z</id></entry></feed>`
	f.poll(t, s)
	f.now += 1800000
	f.body = atomHead + `<entry><id>new-z</id><link href="https://blog.example/team/0"/></entry>
 <entry><link href="https://habr.com/ru/companies/company/articles/42/"/><title>Пример</title></entry>
 <entry><id>old</id><link href="https://blog.example/team/old"/><published>1969-01-01T00:00:00Z</published></entry>
 <entry><link href="https://blog.example/team/?x=1"/><title>Пример</title></entry>
 <entry><link href="https://blog.example/team/?x=2"/><title>Пример</title></entry></feed>`
	f.poll(t, s)
	if number(t, s, "select count(*) from discoveries") != 3 || number(t, s, "select count(*) from discovery_origins") != 4 {
		t.Fatal("wrong identities")
	}
	page, err := s.Inbox(ctx, store.InboxFilter{State: "new", Query: "прИмер", SubscriptionID: 2, Sort: "source", Page: 1})
	must(t, err)
	if len(page.Items) != 1 || page.Items[0].Origins != "Блог, Инфраструктура" || !page.Items[0].Supported {
		t.Fatal(page)
	}
	if number(t, s, `SELECT count(*) FROM discoveries WHERE identity LIKE 'article:blog.example:url-v1:%'`) != 2 {
		t.Fatal("разные параметры общего адреса не должны склеиваться")
	}
	must(t, s.DecideDiscovery(ctx, 2, "new", "save", f.now))
	if number(t, s, `SELECT count(*) FROM articles WHERE adapter='blog.example'`) != 1 || number(t, s, `SELECT count(*) FROM jobs`) != 0 || len(f.requests) != 2 {
		t.Fatal("сохранение находки должно создать только карточку")
	}
	f.now += 1800000
	f.body = rss("https://blog.example/team/old", habr+"42/")
	f.poll(t, s)
	if number(t, s, "select count(*) from discoveries") != 3 {
		t.Fatal("old redelivered")
	}
}

func TestFeedConflictRollsBack(t *testing.T) {
	s, f := setup(t)
	ctx := t.Context()
	f.headers.Set("ETag", `"first"`)
	f.body = rssHead + `<item><link>` + habr + `41/</link><guid>fixed</guid></item>` + rssTail
	f.poll(t, s)
	f.headers.Set("ETag", `"bad"`)
	f.now += 1800000
	f.body = rssHead + `<item><link>` + habr + `42/</link></item><item><link>` + habr + `43/</link><guid>fixed</guid></item>` + rssTail
	if !errors.Is(PollDue(ctx, s, f.client(s), io.Discard), ErrPollFailed) {
		t.Fatal("accepted conflict")
	}
	if number(t, s, `select count(*) from feeds where blocked_reason is not null and etag='"first"' and last_success_at=100000`) != 1 || number(t, s, `select count(*) from feed_keys`) != 1 || number(t, s, `select count(*) from discoveries`) != 0 {
		t.Fatal("partial commit")
	}
	f.now += 1800000
	f.poll(t, s)
	if len(f.requests) != 2 {
		t.Fatal("blocked poll")
	}
	must(t, s.UnblockFeed(ctx, 1, number(t, s, "select revision from feeds")))
	f.body = rss(habr + "42/")
	f.poll(t, s)
	if number(t, s, "select count(*) from discoveries") != 1 {
		t.Fatal("lost after rollback")
	}
}

func TestFeedRetriesAndThrottle(t *testing.T) {
	ctx := t.Context()
	s, f := setup(t)
	c := f.client(s)
	c.Policy.MaxAttempts = 2
	_, err := s.Writer.Exec(`insert into http_limits values('habr.com',110000,'spacing')`)
	must(t, err)
	f.poll(t, s)
	if len(f.requests) != 0 || number(t, s, `select count(*) from feeds where attempts=0 and last_attempt_at is null and lease_token is null`) != 1 || number(t, s, `select count(*) from http_limits`) != 1 {
		t.Fatal("partial reservation")
	}
	f.now = 110000
	f.status = 503
	f.headers.Set("Retry-After", "60")
	if !errors.Is(PollDue(ctx, s, c, io.Discard), ErrPollFailed) {
		t.Fatal("503")
	}
	if number(t, s, `select count(*) from http_limits where until>=170000`) != 0 {
		t.Fatal("503 paused group")
	}
	revision := number(t, s, "select revision from feeds")
	f.now = 169999
	_, err = PollOne(ctx, s, c, 1, revision)
	must(t, err)
	if len(f.requests) != 1 {
		t.Fatal("early retry")
	}
	f.now = 170000
	f.status = 429
	if !errors.Is(PollDue(ctx, s, c, io.Discard), ErrPollFailed) {
		t.Fatal("429")
	}
	if number(t, s, "select retry_at from feeds") != 1970000 || number(t, s, "select count(*) from http_limits where until=230000 and reason='rate_limit'") != 2 {
		t.Fatal("final 429")
	}
	must(t, s.SetFeedInterval(ctx, 1, revision, 5))
	f.now = 480000
	_, err = PollOne(ctx, s, c, 1, revision+1)
	must(t, err)
	if len(f.requests) != 2 {
		t.Fatal("exhaustion bypass")
	}
}

func TestFeedStaleOrFailedWrite(t *testing.T) {
	for mode, want := range map[string]string{
		"pause": "stale", "expire": "stale", "write": "failed", "cancel": "failed", "retry-write": "failed",
		"malformed": "retry_wait", "unconditional304": "retry_wait",
	} {
		t.Run(mode, func(t *testing.T) {
			s, f := setup(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			f.headers.Set("ETag", `"rejected"`)
			f.body = rss(habr + "42/")
			switch mode {
			case "pause":
				f.before = func() { must(t, s.ChangeSubscription(ctx, 1, 2, "pause", f.now)) }
			case "write":
				_, err := s.Writer.Exec(`create trigger deny_seen before insert on subscription_seen begin select raise(abort,'stop');end`)
				must(t, err)
			case "retry-write":
				f.status = 503
				_, err := s.Writer.Exec(`create trigger deny_retry before update of error_count on feeds begin select raise(abort,'secret');end`)
				must(t, err)
			case "cancel":
				f.before = cancel
			case "expire":
				f.before = func() { f.now += 600000 }
			case "malformed":
				f.body += "<x>"
			case "unconditional304":
				f.status = 304
			}
			logged, log := pollLog(ctx)
			if _, err := PollOne(logged, s, f.client(s), 1, 2); err == nil {
				t.Fatal("late response accepted")
			}
			e := pollEvent(t, log, "feed.checked")
			if e["trigger"] != "manual" || e["outcome"] != want || e["added"] != nil || e["read"] != nil || (want == "stale" || mode == "retry-write") && e["next_at"] != nil {
				t.Fatal("неверный итог проверки", e)
			}
			if mode == "write" && (number(t, s, "select error_count from feeds") != 1 || e["next_at"] != deadline(number(t, s, "select next_poll_at from feeds"))) {
				t.Fatal("missing failure report")
			}
			if len(f.requests) != 1 || number(t, s, "select count(*) from feeds where last_success_at is null and etag is null") != 1 || number(t, s, "select count(*) from feed_keys") != 0 || number(t, s, "select count(*) from subscriptions where baseline_at is not null") != 0 {
				t.Fatal("partial response")
			}
		})
	}
}

func TestFeedRetryAfterCancellation(t *testing.T) {
	s, f := setup(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	f.before, f.status = cancel, 503
	f.headers.Set("Retry-After", "3600")
	ctx, log := pollLog(logging.WithWorkerStats(ctx))
	if err := PollDue(ctx, s, f.client(s), io.Discard); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	e := pollEvent(t, log, "feed.checked")
	logging.Stats(ctx).Report(ctx, false)
	if e["outcome"] != "retry_wait" || e["level"] != "WARN" || e["http_status"] != 503.0 || e["next_at"] != deadline(number(t, s, "select retry_at from feeds")) || pollEvent(t, log, "worker.summary")["feeds_checked"] != 1.0 {
		t.Fatal("потерян сохранённый повтор", e)
	}
	s = openStore(t, s.Dir)
	f.before, f.status, f.now = nil, 200, 3_699_999
	f.poll(t, s)
	_, err := PollOne(t.Context(), s, f.client(s), 1, number(t, s, "select revision from feeds"))
	must(t, err)
	if len(f.requests) != 1 || number(t, s, "select max(until) from http_limits") != 104_200 {
		t.Fatal("ранний опрос или общая пауза после 503")
	}
	f.now++
	f.poll(t, s)
	if len(f.requests) != 2 || number(t, s, "select attempts from feeds") != 0 {
		t.Fatal("нет успешного повтора")
	}
}

func TestLastAttemptCancellationKeepsOriginalInterval(t *testing.T) {
	s, f := setup(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	c := f.client(s)
	c.Policy.MaxAttempts = 1
	f.before = cancel
	if err := PollDue(ctx, s, c, io.Discard); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	f.before = nil
	s = openStore(t, s.Dir)
	c = f.client(s)
	c.Policy.MaxAttempts = 1
	must(t, s.SetFeedInterval(t.Context(), 1, 2, 5))
	f.now += 5 * 60000
	_, err := PollOne(t.Context(), s, c, 1, 3)
	must(t, err)
	if len(f.requests) != 1 || number(t, s, `select retry_at from feeds`) != 1900000 {
		t.Fatal("shortened interval bypassed last-attempt floor")
	}
	f.now = 1900000
	must(t, PollDue(t.Context(), s, c, io.Discard))
	if len(f.requests) != 2 {
		t.Fatal("new cycle did not start")
	}
}

func TestOldDuplicateEligibilityIndependentOfOrder(t *testing.T) {
	undated := `<item><link>` + habr + `42/?query=1</link><guid>new</guid></item>`
	old := `<item><link>` + habr + `42/</link><guid>earlier</guid><pubDate>Wed, 31 Dec 1969 00:00:00 +0000</pubDate></item>`
	for _, body := range []string{undated + old, old + undated} {
		s, f := setup(t)
		f.poll(t, s)
		f.now += 1800000
		f.body = rssHead + body + rssTail
		f.poll(t, s)
		if number(t, s, "select count(*) from discoveries") != 0 || number(t, s, "select count(*) from feed_keys") != 2 || number(t, s, "select count(*) from subscription_seen") != 1 {
			t.Errorf("old item leaked for %s", body)
		}
	}
}
