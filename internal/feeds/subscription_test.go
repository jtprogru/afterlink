package feeds

import (
	"context"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jtprogru/afterlink/internal/httpclient"
	"github.com/jtprogru/afterlink/internal/logging"
	"github.com/jtprogru/afterlink/internal/store"
)

func TestNormalizeURL(t *testing.T) {
	for raw, want := range map[string]string{
		"https://NEWS.example":                      "https://news.example/",
		"https://NEWS.example?token=ab%2fC&z=2&z=1": "https://news.example/?token=ab%2fC&z=2&z=1",
		"https://NEWS.example/R%53s/?":              "https://news.example/R%53s/?",
	} {
		u, err := NormalizeURL(raw)
		must(t, err)
		if u.String() != want {
			t.Errorf("получен %q вместо %q", u, want)
		}
	}
	const root = "https://news.example?"
	for _, raw := range []string{root + strings.Repeat("q", 8192-len(root)), "https://news.example:443/", "https://user@news.example/", "https://news.example/#", "https://news.example/тема/%41", root + "password=test"} {
		if _, err := NormalizeURL(raw); err == nil {
			t.Error("принят недопустимый URL")
		}
	}
	if Digest("abc") != "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad" || Group("rss.habr.com") != "habr.com" || Group("rss.news.example") != "rss.news.example" {
		t.Fatal("неверный отпечаток или группа доставки")
	}
}

type subscriptionStore struct {
	lease                           store.FeedLease
	gate                            httpclient.Gate
	groups                          []string
	blockedUntil, extended, spacing int64
	calls                           []string
	idle                            bool
	claimID, revision, acceptedAt   int64
	failedLease                     store.FeedLease
	maxAttempts                     int
	next, retryAt                   int64
	attempts                        int
	acceptErr, failErr              error
	summary                         *store.FeedSummary
	accepted                        *store.FeedIssue
	blocked, released               bool
	releaseCtx                      context.Context
	releaseErr                      error
	failure                         string
}

func (s *subscriptionStore) DueFeeds(ctx context.Context, _ int64) ([]int64, error) {
	s.calls = append(s.calls, "due")
	if s.idle || ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return []int64{s.lease.ID}, nil
}
func (s *subscriptionStore) ClaimFeed(_ context.Context, id, revision int64, _ func() time.Time, _ time.Duration, maxAttempts int) (store.FeedLease, error) {
	s.calls = append(s.calls, "claim")
	s.claimID, s.revision, s.maxAttempts = id, revision, maxAttempts
	return s.lease, nil
}
func (s *subscriptionStore) FeedGate(f store.FeedLease) httpclient.Gate {
	if f.ID != s.lease.ID || f.Token != s.lease.Token || f.Revision != s.lease.Revision {
		return nil
	}
	return s.gate
}
func (s *subscriptionStore) Reserve(_ context.Context, groups []string, now func() int64, spacing int64) (int64, error) {
	s.calls = append(s.calls, "reserve")
	s.groups, s.spacing = groups, spacing
	if now() < s.blockedUntil {
		return s.blockedUntil, nil
	}
	return 0, nil
}
func (s *subscriptionStore) Extend(_ context.Context, groups []string, until int64) error {
	s.calls = append(s.calls, "extend")
	if !slices.Equal(groups, s.groups) {
		return store.ErrInvalid
	}
	s.extended = until
	return nil
}
func (s *subscriptionStore) ReleaseFeed(ctx context.Context, f store.FeedLease) error {
	s.calls = append(s.calls, "release")
	if f.ID != s.lease.ID || f.Token != s.lease.Token {
		return store.ErrLease
	}
	s.releaseCtx = ctx
	if s.releaseErr != nil {
		return s.releaseErr
	}
	s.released = ctx.Err() == nil
	return ctx.Err()
}
func (s *subscriptionStore) FailFeed(ctx context.Context, f store.FeedLease, _ func() time.Time, reason string, blocked bool, retryAt int64, attempts int) (int64, error) {
	s.calls = append(s.calls, "fail")
	s.failedLease = f
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	s.failure, s.blocked, s.retryAt, s.attempts = reason, blocked, retryAt, attempts
	return s.next, s.failErr
}
func (s *subscriptionStore) AcceptFeed(_ context.Context, f store.FeedLease, now func() time.Time, i store.FeedIssue) (store.FeedSummary, int64, error) {
	s.calls = append(s.calls, "accept")
	s.acceptedAt = now().UnixMilli()
	if f.ID != s.lease.ID || f.Token != s.lease.Token || f.Priming != s.lease.Priming || f.EnabledAt != s.lease.EnabledAt || !slices.Equal(f.Scopes, s.lease.Scopes) {
		return store.FeedSummary{}, 0, store.ErrConflict
	}
	if s.acceptErr != nil {
		return store.FeedSummary{}, 0, s.acceptErr
	}
	s.accepted = &i
	if s.summary != nil {
		return *s.summary, s.next, nil
	}
	return i.Summary(), s.next, nil
}

func subscription() (*subscriptionStore, *fakeFeed) {
	const raw = "https://rss.habr.com/private-marker/rss?token=query%2Dmarker"
	s := &subscriptionStore{lease: store.FeedLease{ID: 1, Direct: true, Token: "lease", URL: raw, Host: "rss.habr.com", URLDigest: Digest(raw), EnabledAt: 123, ETag: `"prior"`}}
	s.gate = s
	return s, &fakeFeed{now: 100000, status: 200, headers: http.Header{}, body: rss(), store: s}
}

func TestPollOneReleaseAfterCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f := subscription()
		ctx, cancel := context.WithCancel(context.WithValue(t.Context(), s, "опрос"))
		defer cancel()
		f.before = cancel
		if _, err := PollOne(ctx, s, f.client(), 1, 1); !errors.Is(err, context.Canceled) || !s.released {
			t.Fatal("аренда не освобождена после отмены", err)
		}
		deadline, ok := s.releaseCtx.Deadline()
		if !ok || time.Until(deadline) != 2*time.Second || s.releaseCtx.Value(s) != "опрос" || s.releaseCtx.Err() != context.Canceled {
			t.Fatal("неверный контекст ReleaseFeed", deadline, s.releaseCtx.Err())
		}
	})
}

func TestPollSubscription(t *testing.T) {
	s, f := subscription()
	s.lease.Priming = true
	f.body = rssHead + `<item><link>` + habr + `42/</link><guid>First</guid></item><item><link>/root?ref=a%2Fb#here</link></item><item><link>https://other.example/x</link></item>` + rssTail
	must(t, PollDue(t.Context(), s, f.client(), io.Discard))
	if len(f.requests) != 1 || f.requests[0].URL.String() != s.lease.URL || f.requests[0].Header.Get("If-None-Match") != "" || !slices.Equal(s.groups, []string{"habr.com"}) {
		t.Fatal("неверный адрес, группа или условие при установке границы")
	}
	i := s.accepted
	if i == nil || i.Read != 3 || len(i.Candidates) != 3 || i.Unsupported != 1 || i.Outside != 0 || i.ETag != "" {
		t.Fatal("не все ссылки переданы на запись или сохранён старый ETag")
	}
	candidate := i.Candidates[2]
	if !candidate.Address.IsGeneric() || candidate.Identity != "article:other.example:url-v1:"+Digest("https://other.example/x") || candidate.Key != "link:"+Digest(candidate.Identity) {
		t.Fatal("неверный ключ общего адреса", candidate)
	}
	a, b := i.Candidates[0], i.Candidates[1]
	if a.Key != "guid:First" || a.Identity != "article:habr.com:42" || a.Digest != Digest(a.Identity) || len(a.Matches) != 0 || b.Identity != "url:https://rss.habr.com/root?ref=a%2Fb" || b.Key != "link:"+Digest(b.Identity) {
		t.Fatal("неверные ключи или адреса")
	}
}

func TestSharedFeedScopePriming(t *testing.T) {
	s, f := subscription()
	team := store.FeedScope{ID: 2, Host: "example.org", PathPrefix: "/team/", EnabledAt: 10}
	ops := store.FeedScope{ID: 3, Host: "example.org", PathPrefix: "/ops/", EnabledAt: 20, Priming: true}
	s.lease.Scopes = []store.FeedScope{team, ops}
	s.lease.Modified = "Wed, 21 Oct 2015 07:28:00 GMT"
	f.body = rss("https://example.org/team/a", "https://example.org/ops/b", "https://example.org/team-two/c", "https://example.org/Team/d", "https://sub.example.org/team/e")
	poll := func() {
		t.Helper()
		f.requests, s.accepted = nil, nil
		must(t, PollDue(t.Context(), s, f.client(), io.Discard))
		if len(f.requests) != 1 || s.accepted == nil {
			t.Fatal("нужен один общий выпуск")
		}
	}
	poll()
	if h := f.requests[0].Header; h.Get("If-None-Match") != "" || h.Get("If-Modified-Since") != "" {
		t.Fatal("новый раздел не получил полный выпуск")
	}
	if !slices.Equal(s.groups, []string{"example.org", "habr.com"}) {
		t.Fatal("неверные группы допуска", s.groups)
	}
	items := s.accepted.Candidates
	if len(items) != 5 || s.accepted.Outside != 0 {
		t.Fatal("отбор разделов ограничил прямую подписку")
	}
	for n, want := range [][]store.FeedScope{{team}, {ops}, nil, nil, nil} {
		if !slices.Equal(items[n].Matches, want) {
			t.Fatalf("публикация %d: разделы %v, ожидалось %v", n, items[n].Matches, want)
		}
	}
	s.lease.Scopes[1].Priming = false
	poll()
	if h := f.requests[0].Header; h.Get("If-None-Match") != s.lease.ETag || h.Get("If-Modified-Since") != s.lease.Modified {
		t.Fatal("после установки границ нужны оба валидатора")
	}
}

func TestSectionsWithoutDirectSubscription(t *testing.T) {
	s, f := subscription()
	s.lease.Direct = false
	s.lease.Scopes = []store.FeedScope{
		{ID: 2, Host: "example.org", PathPrefix: "/", Priming: true},
		{ID: 3, Host: "example.org", PathPrefix: "/ops/"},
	}
	f.body = rss("https://example.org/ops/b", "https://other.example/a")
	must(t, PollDue(t.Context(), s, f.client(), io.Discard))
	if i := s.accepted; i == nil || i.Outside != 1 || len(i.Candidates) != 1 || !slices.Equal(i.Candidates[0].Matches, s.lease.Scopes) {
		t.Fatal("общая лента не должна становиться прямой подпиской", i)
	}
	f.requests, s.accepted = nil, nil
	if _, err := ImportCurrent(t.Context(), s, f.client(), 1, 1); !errors.Is(err, store.ErrInvalid) || !s.released || len(f.requests) != 0 || s.accepted != nil {
		t.Fatal("импорт без прямой подписки должен освободить аренду до GET", err)
	}
}

func TestManualPollKind(t *testing.T) {
	for _, direct := range []bool{false, true} {
		s, f := subscription()
		poll := PollSection
		if !direct {
			s.lease.Direct = false
			s.lease.Scopes = []store.FeedScope{{ID: 2, Host: "example.org", PathPrefix: "/"}}
			poll = PollDirect
		}
		if _, err := poll(t.Context(), s, f.client(), 1, 1); !errors.Is(err, store.ErrConflict) || !s.released || len(f.requests) != 0 {
			t.Fatal("опрос через другой вид подписки", direct, err)
		}
	}
}

func TestRunPoller(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f := subscription()
		c := f.client()
		c.Now = time.Now
		start := time.Now()
		var attempts []time.Duration
		f.body = rss(habr + "42/")
		f.before = func() {
			attempts = append(attempts, time.Since(start))
			if len(attempts) == 1 {
				f.status = http.StatusServiceUnavailable
			} else {
				f.status = http.StatusOK
			}
		}
		ctx, cancel := context.WithTimeout(t.Context(), 61*time.Second)
		defer cancel()
		if err := RunPoller(ctx, s, c); !errors.Is(err, context.DeadlineExceeded) || time.Since(start) != 61*time.Second {
			t.Fatal("остановка опроса", err)
		}
		if !slices.Equal(attempts, []time.Duration{0, time.Minute}) || s.failure != "HTTP 503" || s.accepted == nil || len(s.accepted.Candidates) != 1 || s.accepted.ImportCurrent {
			t.Fatal("нет первого обхода или обычной проверки после ошибки издателя", attempts)
		}
	})
}

func TestFirstCheckAfterBlogLookup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f := subscription()
		s.lease.Priming = true
		c := f.client()
		c.Now = time.Now
		start := time.Now()
		s.blockedUntil = start.Add(5 * time.Second).UnixMilli()
		_, err := PollOne(t.Context(), s, c, 1, 1)
		if err != nil || time.Since(start) != 5*time.Second || len(f.requests) != 1 || s.accepted == nil {
			t.Fatal("не дождались короткой паузы после поиска", time.Since(start), len(f.requests), err)
		}
		start = time.Now()
		s.blockedUntil = start.Add(time.Minute).UnixMilli()
		_, err = PollOne(t.Context(), s, c, 1, 1)
		if err != nil || time.Since(start) != 0 || len(f.requests) != 1 {
			t.Fatal("ожидание долгой отсрочки", err)
		}
	})
}

func TestPollOneEvents(t *testing.T) {
	s, f := subscription()
	ctx, log := pollLog(t.Context())
	f.status = 304
	_, err := PollOne(ctx, s, f.client(), 1, 0)
	must(t, err)
	e := pollEvent(t, log, "feed.checked")
	if e["trigger"] != "manual" || e["level"] != "INFO" || e["outcome"] != "not_modified" {
		t.Fatal("ручной 304", e)
	}
	pollEvent(t, log, "outbound.request")
	log.Reset()
	f.status = 403
	report, err := PollOne(ctx, s, f.client(), 1, 1)
	e = pollEvent(t, log, "feed.checked")
	if !errors.Is(err, ErrPollFailed) || report != "HTTP 403; заблокировано до ручной проверки" || e["level"] != "WARN" || e["outcome"] != "blocked" || e["next_at"] != nil {
		t.Fatal("ошибка блокировки", e)
	}
}

func TestPollDueReleaseFailure(t *testing.T) {
	s, f := subscription()
	s.blockedUntil = f.now + 60000
	ctx, log := pollLog(logging.WithWorkerStats(t.Context()))
	must(t, PollDue(ctx, s, f.client(), io.Discard))
	e := pollEvent(t, log, "feed.checked")
	if e["outcome"] != "deferred" || e["http_status"] != nil || e["next_at"] != deadline(s.blockedUntil) {
		t.Fatal("отсрочка до GET", e)
	}
	log.Reset()
	s.releaseErr = errors.New("secret")
	if err := PollDue(ctx, s, f.client(), io.Discard); !errors.Is(err, s.releaseErr) {
		t.Fatal("потеряна ошибка освобождения аренды")
	}
	e = pollEvent(t, log, "feed.checked")
	logging.Stats(ctx).Report(ctx, false)
	if e["level"] != "ERROR" || e["stage"] != "release" || e["outcome"] != "failed" || e["next_at"] != nil || pollEvent(t, log, "worker.summary")["feeds_checked"] != 0.0 || len(f.requests) != 0 {
		t.Fatal("ошибка освобождения аренды", e)
	}
	log.Reset()
	s.releaseErr = store.ErrConflict
	if _, err := PollOne(ctx, s, f.client(), 1, 1); !errors.Is(err, s.releaseErr) {
		t.Fatal("не передан отказ освобождения аренды")
	}
	e = pollEvent(t, log, "feed.checked")
	if e["level"] != "ERROR" || e["stage"] != "release" || e["outcome"] != "failed" {
		t.Fatal("ошибка освобождения — не устаревший результат", e)
	}
}

func TestImportCurrent(t *testing.T) {
	s, f := subscription()
	s.lease.Modified = "Sat, 01 Jan 2000 00:00:00 GMT"
	f.body = rss(habr + "42/")
	if _, err := ImportCurrent(t.Context(), s, f.client(), 1, 0); !errors.Is(err, store.ErrInvalid) || len(f.requests) != 0 {
		t.Fatal("импорт без ревизии", err)
	}
	ctx, log := pollLog(t.Context())
	if _, err := ImportCurrent(ctx, s, f.client(), 1, 3); err != nil || len(f.requests) != 1 || s.accepted == nil || !s.accepted.ImportCurrent || len(s.accepted.Candidates) != 1 {
		t.Fatal("не принят текущий выпуск", err)
	}
	e := pollEvent(t, log, "feed.checked")
	if e["trigger"] != "import" || e["level"] != "INFO" || e["outcome"] != "accepted" || e["outside"] != nil || e["baseline"] != nil {
		t.Fatal("импорт", e)
	}
	if h := f.requests[0].Header; len(h.Values("If-None-Match"))+len(h.Values("If-Modified-Since")) != 0 {
		t.Fatal("условный запрос при импорте")
	}
	s.accepted = nil
	f.status = 304
	if _, err := ImportCurrent(t.Context(), s, f.client(), 1, 3); !errors.Is(err, ErrPollFailed) || s.accepted != nil {
		t.Fatal("импорт не должен принимать 304", err)
	}
}

func TestPollSubscriptionRejectsSubstitution(t *testing.T) {
	for _, mode := range []string{"host", "digest", "unsafe", "unnormalized", "nil gate"} {
		t.Run(mode, func(t *testing.T) {
			s, f := subscription()
			switch mode {
			case "host":
				s.lease.Host = "other.example"
			case "digest":
				s.lease.URL += "x"
			case "unsafe":
				s.lease.URL = "http://rss.habr.com/private-marker"
				s.lease.URLDigest = Digest(s.lease.URL)
			case "unnormalized":
				s.lease.URL = "https://rss.habr.com"
				s.lease.URLDigest = Digest(s.lease.URL)
			case "nil gate":
				s.gate = nil
			}
			report, err := PollOne(t.Context(), s, f.client(), 1, 1)
			if err == nil || len(f.requests) != 0 || s.groups != nil || s.accepted != nil || strings.Contains(report+s.failure+err.Error(), "marker") {
				t.Fatal("подмена не остановлена до GET или утечка в диагностике")
			}
			if mode == "nil gate" {
				if !s.released || !errors.Is(err, store.ErrInvalid) {
					t.Fatal("неверная обработка отсутствия допуска")
				}
			} else if !s.blocked || !errors.Is(err, ErrPollFailed) {
				t.Fatal("подмена не заблокирована")
			}
		})
	}
}

func TestPollSubscriptionReflections(t *testing.T) {
	s, f := subscription()
	s.lease.URL += "&user=owner123&user=dns.example"
	s.lease.URLDigest = Digest(s.lease.URL)
	f.headers.Set("ETag", `"private%2Dmarker"`)
	f.body = atomHead + `<link rel="self" href="/private-marker"/>
	<entry><link href="/x"/><id>query-marker</id><title>100% query%2dmarker</title><author><name>Автор</name></author></entry>
	<entry><link href="/y"/><title>Название</title><author><name>private-marker</name></author></entry>
	<entry><link href="https://other.example/private%2Dmarker"/></entry>
	<entry><link href="/z?ref=query-marker"/></entry>
	<entry><link href="https://QUERY-MARKER.example/"/></entry>
	<entry><link href="https://dns.example/"/></entry>
	<entry><link href="/z?ref=owner123"/></entry>
	<entry><link href="/z?token=other"/></entry></feed>`
	must(t, PollDue(t.Context(), s, f.client(), io.Discard))
	i := s.accepted
	if i == nil || i.Read != 8 || i.Invalid != 6 || len(i.Candidates) != 2 || i.ETag != "" {
		t.Fatal("сохранена отражённая ссылка или валидатор")
	}
	a, b := i.Candidates[0], i.Candidates[1]
	if a.Key != "id:query-marker" || a.Meta.Title != "" || a.Meta.Author != "Автор" || b.Meta.Author != "" || b.Meta.Title != "Название" {
		t.Fatal("неверная фильтрация метаданных или подмена ключа издателя до хеширования")
	}
}

func TestPollSubscriptionShortMarkers(t *testing.T) {
	s, f := subscription()
	s.lease.URL = "https://rss.habr.com/rss?token=com&token=https&api_key=habr&%73ig=xy&hub=devops"
	s.lease.URLDigest = Digest(s.lease.URL)
	f.body = rss(habr+"42/", "/devops", "/query?ref=xy", "/abc?ref=com")
	must(t, PollDue(t.Context(), s, f.client(), io.Discard))
	if s.accepted == nil || len(s.accepted.Candidates) != 2 || s.accepted.Invalid != 2 {
		t.Fatal("короткий маркер: ложное совпадение с хостом или пропуск в параметрах")
	}
}

func TestPollSubscription304(t *testing.T) {
	const date = "Wed, 21 Oct 2015 07:28:00 GMT"
	for _, tc := range []struct {
		name, tag, modified, sentTag string
		priming, reject              bool
	}{
		{"собственный ETag", `"good"`, "", `"good"`, false, false},
		{"только дата", `bad`, date, "", false, false},
		{"отражённый ETag", `"query-marker"`, "", "", false, true},
		{"граница", `"old"`, "", "", true, true},
		{"граница раздела", `"old"`, "", "", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f := subscription()
			s.lease.ETag, s.lease.Modified, s.lease.Priming = tc.tag, tc.modified, tc.priming
			if tc.name == "граница раздела" {
				s.lease.Scopes = []store.FeedScope{{ID: 2, Host: "example.org", PathPrefix: "/", Priming: true}}
			}
			f.status = 304
			f.headers.Set("ETag", `"private-marker"`)
			err := PollDue(t.Context(), s, f.client(), io.Discard)
			if len(f.requests) != 1 || f.requests[0].Header.Get("If-None-Match") != tc.sentTag || f.requests[0].Header.Get("If-Modified-Since") != tc.modified {
				t.Fatal("отправлены неверные условия")
			}
			if tc.reject {
				if !errors.Is(err, ErrPollFailed) || s.accepted != nil {
					t.Fatal("принят безусловный 304")
				}
				return
			}
			must(t, err)
			i := s.accepted
			if i == nil || i.Format != "" || len(i.Candidates) != 0 || i.ETag != tc.sentTag || i.Modified != tc.modified {
				t.Fatal("после 304 нужны только безопасные валидаторы")
			}
		})
	}
}

func TestPollRequiresFeedGate(t *testing.T) {
	for _, setup := range []func() (*subscriptionStore, *fakeFeed){subscription, sectionFeed} {
		s, f := setup()
		// Обёртка передаёт только методы контракта FeedStore.
		wrapped := struct{ FeedStore }{s}
		s.gate = nil
		if err := PollDue(t.Context(), wrapped, f.client(), io.Discard); !errors.Is(err, store.ErrInvalid) || !s.released || len(f.requests) != 0 {
			t.Fatal("без допуска нужно освободить аренду до GET", s.lease.Direct, err)
		}
		s.checkCalls(t, "due claim release")
		s.gate = s
		f.status = 429
		f.headers.Set("Retry-After", "60")
		if err := PollDue(t.Context(), wrapped, f.client(), io.Discard); !errors.Is(err, ErrPollFailed) || s.extended != f.now+60_000 || s.retryAt != s.extended {
			t.Fatal("потерян Retry-After", s.lease.Direct, err)
		}
		s.checkCalls(t, "due claim reserve GET extend fail")
	}
}

func TestEngineeringBlogFeed(t *testing.T) {
	const raw = "https://www.toptal.com/developers/blog.rss"
	const article = "https://www.toptal.com/developers/android/example-post"
	s, f := subscription()
	s.lease.Host, s.lease.URL, s.lease.URLDigest = "www.toptal.com", raw, Digest(raw)
	f.body = rssHead + `<item><title>Пример</title><link>` + article + `</link><guid isPermaLink="false">example-post</guid></item>` + rssTail
	must(t, PollDue(t.Context(), s, f.client(), io.Discard))
	if len(f.requests) != 1 || s.accepted == nil || len(s.accepted.Candidates) != 1 || s.accepted.Candidates[0].Identity != "article:www.toptal.com:developers/android/example-post" || s.accepted.Unsupported != 0 {
		t.Fatal("публичный раздел принят за токен или адрес статьи потерян")
	}
	for _, other := range []string{raw + "?token=developers", "https://other.example/developers/blog.rss", "https://www.toptal.com/private/developers/blog.rss"} {
		u, err := NormalizeURL(other)
		must(t, err)
		if !ReflectsFeed(u, nil, "developers") {
			t.Fatal("ослаблена защита других лент")
		}
	}
}

func TestHabrBusinessFeed(t *testing.T) {
	_, f := subscription()
	f.body = rss(habr+"620/", "https://business.habr.com/ru/publications/620?from=rss")
	issue := f.poll(t)
	if Group("business.habr.com") != "habr.com" || len(issue.Candidates) != 2 || issue.Candidates[0].Identity != "article:habr.com:620" || issue.Candidates[1].Identity != "article:business.habr.com:620" {
		t.Fatal("неверная группа или ключи публикаций", issue.Candidates)
	}
}

func TestPublicArticleRoute(t *testing.T) {
	s, f := subscription()
	s.lease.URL = "https://habr.com/ru/rss/articles/"
	s.lease.Host, s.lease.URLDigest = "habr.com", Digest(s.lease.URL)
	f.body = rss("https://habr.com/ru/articles/42/")
	must(t, PollDue(t.Context(), s, f.client(), io.Discard))
	if len(s.accepted.Candidates) != 1 {
		t.Fatal("маршрут сайта принят за персональный идентификатор")
	}
}

func TestUnrepresentableDates(t *testing.T) {
	for _, date := range []string{"2099-01-01T00:00:00+16:00", "0000-01-01T00:00:00Z"} {
		i, err := Decode([]byte(atomHead + `<entry><link href="/ok"/><published>` + date + `</published></entry></feed>`))
		if err != nil || len(i.Items) != 1 || i.Items[0].PublishedAt != "" {
			t.Error("недопустимая дата не отброшена", date, err)
		}
	}
}

func TestPollSubscriptionEncodedReflections(t *testing.T) {
	for _, tc := range []struct{ raw, title, ref string }{
		{"https://rss.habr.com/R%53S", "https://rss.habr.com/RSS", "https%3A%2F%2Frss.habr.com%2FRSS"},
		{"https://rss.habr.com/rss?token=part+two", "part+two", "part+two"},
		{"https://rss.habr.com/rss?token=red%20fox+42", "red%20fox+42", "red%20fox+42"},
	} {
		s, f := subscription()
		s.lease.URL, s.lease.URLDigest = tc.raw, Digest(tc.raw)
		f.body = rssHead + `<item><link>/ok</link><title>` + tc.title + `</title></item><item><link>/no?ref=` + tc.ref + `</link></item>` + rssTail
		must(t, PollDue(t.Context(), s, f.client(), io.Discard))
		if s.accepted == nil || len(s.accepted.Candidates) != 1 || s.accepted.Candidates[0].Meta.Title != "" {
			t.Error("отражённый адрес или параметр в другом кодировании")
		}
	}
}
