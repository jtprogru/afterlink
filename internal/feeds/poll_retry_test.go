package feeds

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/jtprogru/afterlink/internal/logging"
	"github.com/jtprogru/afterlink/internal/store"
)

func TestFeedSharesHTTPBudget(t *testing.T) {
	s, f := sectionFeed()
	f.status, s.next = 429, 160_000
	f.headers.Set("Retry-After", "60")
	if err := PollDue(t.Context(), s, f.client(), io.Discard); !errors.Is(err, ErrPollFailed) {
		t.Fatal("принят 429", err)
	}
	s.checkCalls(t, "due claim reserve GET extend fail")
	if !slices.Equal(s.groups, []string{"habr.com", "news.example"}) || s.extended != 160_000 || s.retryAt != s.extended || s.attempts != 1 || s.failure != "HTTP 429" {
		t.Fatal("потеряна общая пауза", s.groups, s.extended, s.retryAt)
	}
	f.now, f.status, s.blockedUntil = 159_000, 200, s.extended
	must(t, PollDue(t.Context(), s, f.client(), io.Discard))
	s.checkCalls(t, "due claim reserve release")
	f.now = 160_000
	f.poll(t)
	if len(f.requests) != 2 {
		t.Fatal("лишний GET или потерян повтор")
	}
}

func TestFeedConflictRollsBack(t *testing.T) {
	s, f := sectionFeed()
	s.lease.ETag = `"first"`
	f.headers.Set("ETag", `"bad"`)
	f.body = rssHead + `<item><link>` + habr + `42/</link></item><item><link>` + habr + `43/</link><guid>fixed</guid></item>` + rssTail
	s.acceptErr = store.ErrConflict
	if err := PollDue(t.Context(), s, f.client(), io.Discard); !errors.Is(err, ErrPollFailed) {
		t.Fatal("принят конфликт ключа", err)
	}
	s.checkCalls(t, "due claim reserve GET accept fail")
	if !s.blocked || !strings.Contains(s.failure, "конфликт идентичности") || s.retryAt != 0 || s.attempts != 0 {
		t.Fatal("конфликт должен остановить опрос", s.failure)
	}
	s.idle = true
	must(t, PollDue(t.Context(), s, f.client(), io.Discard))
	s.checkCalls(t, "due")
	s.idle, s.acceptErr, f.body = false, nil, rss(habr+"42/")
	f.headers.Del("ETag")
	if i := f.poll(t); len(i.Candidates) != 1 || f.requests[1].Header.Get("If-None-Match") != `"first"` {
		t.Fatal("не продолжен опрос с последнего принятого выпуска", i)
	}
}

func TestFeedRetriesAndThrottle(t *testing.T) {
	s, f := sectionFeed()
	c := f.client()
	c.Policy.MaxAttempts = 2
	s.blockedUntil = 110_000
	must(t, PollDue(t.Context(), s, c, io.Discard))
	s.checkCalls(t, "due claim reserve release")
	if !s.released || s.maxAttempts != 2 || s.spacing != 4200 {
		t.Fatal("допуск при паузе", s.maxAttempts, s.spacing)
	}
	f.now, f.status, s.next = 110_000, 503, 170_000
	f.headers.Set("Retry-After", "60")
	if !errors.Is(PollDue(t.Context(), s, c, io.Discard), ErrPollFailed) {
		t.Fatal("принят 503")
	}
	s.checkCalls(t, "due claim reserve GET fail")
	if s.extended != 0 || s.retryAt != 170_000 || s.attempts != 1 || s.failure != "HTTP 503" || s.blocked {
		t.Fatal("503 откладывает только ленту", s.extended, s.retryAt, s.attempts)
	}
	f.now = 169_999
	s.lease.Token, s.lease.Until = "", s.next
	report, err := PollOne(t.Context(), s, c, 1, 2)
	must(t, err)
	s.checkCalls(t, "claim")
	if s.revision != 2 || report != "отложено до "+deadline(170_000) {
		t.Fatal("ручной опрос до срока", report)
	}
	f.now, f.status, s.next = 170_000, 429, 1_970_000
	s.lease.Token, s.lease.Attempts, s.lease.FinalAttempt = "next", 1, true
	var out strings.Builder
	if !errors.Is(PollDue(t.Context(), s, c, &out), ErrPollFailed) {
		t.Fatal("принят 429")
	}
	s.checkCalls(t, "due claim reserve GET extend fail")
	if s.retryAt != 230_000 || s.extended != 230_000 || s.attempts != 0 || !strings.Contains(out.String(), deadline(s.next)) {
		t.Fatal("последняя попытка: отдельные сроки группы и ленты", s.retryAt, s.extended, s.attempts, out.String())
	}
}

func TestFeedStaleOrFailedWrite(t *testing.T) {
	for _, tc := range []struct{ mode, outcome, afterGET string }{
		{"pause", "stale", "accept release"}, {"expire", "stale", "accept release"},
		{"write", "failed", "accept fail"}, {"cancel", "failed", "release"}, {"retry-write", "failed", "fail release"},
		{"malformed", "retry_wait", "fail"}, {"unconditional304", "retry_wait", "fail"},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			s, f := sectionFeed()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			s.lease.Scopes[0].Priming = true
			s.next = 1_900_000
			f.headers.Set("ETag", `"rejected"`)
			f.body = rss(habr + "42/")
			want := ErrPollFailed
			switch tc.mode {
			case "pause", "expire":
				want = store.ErrLease
				f.before = func() {
					if tc.mode == "expire" {
						f.now += 600_000
					}
					s.acceptErr = store.ErrLease
				}
			case "write":
				s.acceptErr, want = store.ErrDatabase, store.ErrDatabase
			case "retry-write":
				f.status, s.failErr = 503, errors.New("secret")
				want = s.failErr
			case "cancel":
				f.before, want = cancel, context.Canceled
			case "malformed":
				f.body += "<x>"
			case "unconditional304":
				f.status = 304
			}
			logged, log := pollLog(ctx)
			if _, err := PollOne(logged, s, f.client(), 1, 2); !errors.Is(err, want) {
				t.Fatal("неверный отказ", err)
			}
			s.checkCalls(t, "claim reserve GET "+tc.afterGET)
			if strings.HasPrefix(tc.afterGET, "accept") && s.acceptedAt != f.now {
				t.Fatal("приём выпуска не учитывает время после GET", s.acceptedAt, f.now)
			}
			e := pollEvent(t, log, "feed.checked")
			if s.claimID != 1 || s.revision != 2 || s.accepted != nil || e["trigger"] != "manual" || e["outcome"] != tc.outcome || e["added"] != nil || e["read"] != nil {
				t.Fatal("неверный итог проверки", e)
			}
			if tc.mode == "write" && (s.failure != "ошибка записи выпуска" || s.retryAt != 0 || s.attempts != 0) {
				t.Fatal("не передана ошибка записи", s.failure)
			}
			if s.released && e["next_at"] != nil || !s.released && e["next_at"] != deadline(s.next) {
				t.Fatal("неверный срок после ошибки", e)
			}
		})
	}
}

func TestFeedRetryAfterCancellation(t *testing.T) {
	s, f := sectionFeed()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	f.before, f.status, s.next = cancel, 503, 3_700_000
	f.headers.Set("Retry-After", "3600")
	ctx, log := pollLog(logging.WithWorkerStats(ctx))
	if err := PollDue(ctx, s, f.client(), io.Discard); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	s.checkCalls(t, "due claim reserve GET fail")
	e := pollEvent(t, log, "feed.checked")
	logging.Stats(ctx).Report(ctx, false)
	if s.failedLease.Token != s.lease.Token || s.failedLease.Revision != 2 || s.failure != "HTTP 503" || s.retryAt != 3_700_000 || s.attempts != 1 || s.extended != 0 || s.spacing != 4200 ||
		e["outcome"] != "retry_wait" || e["level"] != "WARN" || e["http_status"] != 503.0 || e["next_at"] != deadline(s.retryAt) || pollEvent(t, log, "worker.summary")["feeds_checked"] != 1.0 {
		t.Fatal("потерян сохранённый повтор", e)
	}
	next, retry := sectionFeed()
	next.lease.Token, next.lease.Until, next.lease.Attempts = "", s.retryAt, 1
	retry.now = s.retryAt - 1
	_, err := PollOne(t.Context(), next, retry.client(), 1, 2)
	must(t, err)
	next.checkCalls(t, "claim")
	retry.now++
	next.lease.Token = "retry"
	retry.poll(t)
}

func TestLastAttemptCancellationKeepsOriginalInterval(t *testing.T) {
	s, f := sectionFeed()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	c := f.client()
	c.Policy.MaxAttempts = 1
	s.lease.FinalAttempt = true
	f.before = cancel
	if err := PollDue(ctx, s, c, io.Discard); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	s.checkCalls(t, "due claim reserve GET release")
	if !s.released || s.maxAttempts != 1 {
		t.Fatal("отмена не освободила последнюю попытку")
	}
	// После сокращения интервала прежний срок возвращает ClaimFeed.
	f.now, f.before = 400_000, nil
	s.lease = store.FeedLease{ID: 1, Revision: 3, Interval: 300_000, Until: 1_900_000}
	report, err := PollOne(t.Context(), s, c, 1, 3)
	must(t, err)
	s.checkCalls(t, "claim")
	if s.revision != 3 || report != "отложено до "+deadline(1_900_000) || len(f.requests) != 1 {
		t.Fatal("обход ограничения последней попытки", report)
	}
}
