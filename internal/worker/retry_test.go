package worker

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jtprogru/afterlink/internal/httpclient"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

const original = "https://habr.com/ru/articles/42/"
const page = `<article data-article-id="42"><h1>Заголовок</h1><div id="post-content-body"><p>Тело публикации</p></div></article>`

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func reply(status int, contentType, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {contentType}}, Body: io.NopCloser(strings.NewReader(body)), ContentLength: int64(len(body))}
}

// Проверяем аргументы допуска, а решение о нём оставляем publicationGate.
type retryProbe struct {
	*publicationQueue
	t                                            *testing.T
	gate                                         httpclient.Gate
	group                                        string
	spacing, extension                           int64
	defersBefore, failuresBefore, requestsBefore int
}

func (p *retryProbe) PageGate(j store.Publication, attempt int) httpclient.Gate {
	if p.gate != nil || j != p.work.Publication || attempt != p.work.Attempts+1 {
		p.t.Fatal("неверный допуск попытки", j, attempt)
	}
	p.gate = p.publicationQueue.PageGate(j, attempt)
	return p
}

func (p *retryProbe) Reserve(ctx context.Context, groups []string, now func() int64, spacing int64) (int64, error) {
	if p.group != "" || len(groups) != 1 || !strings.HasPrefix(p.pageURL, "https://"+groups[0]+"/") || now() != p.ms || spacing <= 0 || p.requests != p.requestsBefore {
		p.t.Fatal("неверный Reserve", groups, spacing)
	}
	p.group, p.spacing = groups[0], spacing
	return p.gate.Reserve(ctx, groups, now, spacing)
}

func (p *retryProbe) Extend(ctx context.Context, groups []string, until int64) error {
	if p.extension != 0 || until <= 0 || len(groups) != 1 || groups[0] != p.group || p.requests != p.requestsBefore+1 || p.defers != p.defersBefore || p.failures != p.failuresBefore {
		p.t.Fatal("Extend вне промежутка между GET и записью исхода", groups, until)
	}
	p.extension = until
	return p.gate.Extend(ctx, groups, until)
}

func (p *retryProbe) CheckpointHTML(ctx context.Context, j store.Publication, raw []byte, meta source.Metadata) (store.Publication, error) {
	if j != p.work.Publication || p.requests != p.requestsBefore+1 || p.staged != 0 || p.published != 0 || p.pageURL == original && string(raw) != page {
		p.t.Fatal("неверная контрольная точка HTML")
	}
	return p.publicationQueue.CheckpointHTML(ctx, j, raw, meta)
}

type retryStep struct {
	send                           transport
	spacing, extension             int64
	defers, failures, publications int
	idle                           bool
	err                            error
}

func checkRetryStep(t *testing.T, q *publicationQueue, want retryStep) {
	t.Helper()
	p := &retryProbe{publicationQueue: q, t: t, defersBefore: q.defers, failuresBefore: q.failures, requestsBefore: q.requests}
	claims, attempts, gets := q.claims, q.work.Attempts, 0
	q.send = nil
	if want.send != nil {
		gets = 1
		q.send = func(r *http.Request) (*http.Response, error) {
			if r.URL.String() != q.pageURL || p.group == "" || q.work.Attempts != attempts+1 ||
				q.defers != p.defersBefore || q.failures != p.failuresBefore || q.checkpoints != 0 {
				t.Fatal("неверный GET или порядок операций", r.URL, q.work.Attempts)
			}
			return want.send(r)
		}
	}
	taken, err := WorkOnce(q.ctx, p, q.client)
	if taken == want.idle || !errors.Is(err, want.err) || q.claims != claims+1 {
		t.Fatal("захват и результат", taken, err, q.claims-claims)
	}
	if p.spacing != want.spacing || p.extension != want.extension || q.requests-p.requestsBefore != gets || q.work.Attempts-attempts != gets {
		t.Fatal("допуск, продление, запросы, попытки", p.spacing, p.extension, q.requests-p.requestsBefore, q.work.Attempts-attempts)
	}
	if q.defers-p.defersBefore != want.defers || q.failures-p.failuresBefore != want.failures ||
		q.checkpoints != want.publications || q.staged != want.publications || q.published != want.publications || q.finished || q.saved != "" {
		t.Fatal("записи: отложено, отказ, HTML, Markdown, публикация", q.defers-p.defersBefore, q.failures-p.failuresBefore, q.checkpoints, q.staged, q.published)
	}
}

func retryResponse(status int, after string) transport {
	return func(*http.Request) (*http.Response, error) {
		if status == 200 {
			return reply(status, "text/html; charset=utf-8", page), nil
		}
		r := reply(status, "", "")
		r.Header.Set("Retry-After", after)
		return r, nil
	}
}

func checkRetryDeadline(t *testing.T, q *publicationQueue, until int64, message string) {
	t.Helper()
	if q.deferred != until || q.work.RedirectURL != "" || q.work.RedirectHops != 0 || q.deferredCheck == nil || *q.deferredCheck != (store.PageCheck{Message: message}) {
		t.Fatal("срок или проверка оригинала", q.deferred, q.deferredCheck, q.work)
	}
}

func TestCheckAndJobRollbackTogether(t *testing.T) {
	for _, status := range []int{503, 403} {
		q := newPublicationQueue(t)
		q.transitionErr = store.ErrDatabase
		step := retryStep{send: retryResponse(status, "600"), spacing: 4200, err: store.ErrDatabase}
		if status == 503 {
			step.defers = 1
		} else {
			step.failures = 1
		}
		checkRetryStep(t, q, step)
		e := q.finishedEvent(t, "storage_error", "ERROR")
		if e["next_at"] != nil || q.deferred != 0 {
			t.Fatal("сбой записи принят за назначенный повтор", e)
		}
		if status == 503 {
			if e["stage"] != "defer" || q.deferredCheck == nil || *q.deferredCheck != (store.PageCheck{Message: "HTTP 503"}) {
				t.Fatal("проверка должна передаваться вместе с повтором", q.deferredCheck)
			}
		} else if e["stage"] != "fail" || q.failure != "unavailable" || q.check == nil || *q.check != (store.PageCheck{Message: "HTTP 403", Unavailable: true}) {
			t.Fatal("проверка должна передаваться вместе с отказом", q.check)
		}
	}
}

func TestRetryAfterRestart(t *testing.T) {
	q := newPublicationQueue(t)
	checkRetryStep(t, q, retryStep{send: retryResponse(503, ""), spacing: 4200, defers: 1})
	checkRetryDeadline(t, q, 105_000, "HTTP 503")

	// При повторном захвате обработчик получает прогресс задания от хранилища.
	next := newPublicationQueue(t)
	next.work, next.deferred = q.work, q.deferred
	next.ms = 104_900
	checkRetryStep(t, next, retryStep{idle: true})
	next.ms = 105_000
	checkRetryStep(t, next, retryStep{send: retryResponse(200, ""), spacing: 4200, publications: 1})
	if e := next.finishedEvent(t, "published", "INFO"); e["attempts_used"] != 2.0 || !strings.Contains(string(next.markdown), "Тело публикации") {
		t.Fatal("нет пары на второй попытке", e)
	}
}

func TestBackoff(t *testing.T) {
	for _, tc := range []struct {
		name                       string
		part, until, first, second int64
	}{
		{"min", 0, 104200, 105000, 115000}, {"mid", 1, 105100, 106000, 117000}, {"max", 2, 106000, 107000, 119000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := newPublicationQueue(t)
			q.client.Random = func(lo, hi int64) int64 { return lo + (hi-lo)*tc.part/2 }
			step := retryStep{send: retryResponse(503, ""), spacing: tc.until - q.ms, defers: 1}
			checkRetryStep(t, q, step)
			checkRetryDeadline(t, q, tc.first, "HTTP 503")
			q.ms = tc.first
			checkRetryStep(t, q, step)
			checkRetryDeadline(t, q, tc.second, "HTTP 503")
		})
	}
}

func TestRetryReducedBudget(t *testing.T) {
	q := newPublicationQueue(t)
	checkRetryStep(t, q, retryStep{send: retryResponse(503, ""), spacing: 4200, defers: 1})
	checkRetryDeadline(t, q, 105_000, "HTTP 503")
	next := newPublicationQueue(t)
	next.work, next.deferred = q.work, q.deferred
	next.client.Policy.MaxAttempts = 1
	next.ms = 104_999
	checkRetryStep(t, next, retryStep{idle: true})
	next.ms++
	checkRetryStep(t, next, retryStep{failures: 1})
	if next.failure != "http" || next.check != nil || next.work.Attempts != 1 {
		t.Fatal("вымышленный отказ источника", next.failure, next.check)
	}
}

func TestRetryThrottled(t *testing.T) {
	q := newPublicationQueue(t)
	q.blocked = 160_000
	checkRetryStep(t, q, retryStep{spacing: 4200, defers: 1})
	if q.deferred != q.blocked || q.deferredCheck != nil {
		t.Fatal("попытка до разрешения", q.deferred, q.deferredCheck)
	}
	checkRetryStep(t, q, retryStep{idle: true})
	if e := q.finishedEvent(t, "waiting_gate", "INFO"); e["next_at"] != deadline(160_000) || e["attempts_used"] != 0.0 {
		t.Fatal(e)
	}
}

func TestCancellationDuringGET(t *testing.T) {
	q := newPublicationQueue(t)
	ctx, cancel := context.WithCancel(q.ctx)
	defer cancel()
	q.ctx = ctx
	checkRetryStep(t, q, retryStep{spacing: 4200, err: context.Canceled, send: func(r *http.Request) (*http.Response, error) {
		cancel()
		return nil, r.Context().Err()
	}})
	q.finishedEvent(t, "interrupted", "INFO")
}

func TestRetryAfterCancelledResponse(t *testing.T) {
	q := newPublicationQueue(t)
	ctx, cancel := context.WithCancel(q.ctx)
	defer cancel()
	q.ctx = ctx
	checkRetryStep(t, q, retryStep{spacing: 4200, err: context.Canceled, defers: 1, send: func(*http.Request) (*http.Response, error) {
		r := reply(503, "", "")
		r.Header.Set("Retry-After", "3600")
		cancel()
		return r, nil
	}})
	checkRetryDeadline(t, q, 3_700_000, "HTTP 503")
	e := q.finishedEvent(t, "retry_wait", "WARN")
	if e["next_at"] != deadline(3_700_000) || e["http_status"] != 503.0 || e["attempts_used"] != 1.0 {
		t.Fatal("не отмечен зафиксированный повтор")
	}
	next := newPublicationQueue(t)
	next.work, next.deferred = q.work, q.deferred
	next.ms = 3_699_999
	checkRetryStep(t, next, retryStep{idle: true})
	next.ms++
	checkRetryStep(t, next, retryStep{send: retryResponse(200, ""), spacing: 4200, publications: 1})
}

func TestRetrySourceFailures(t *testing.T) {
	for _, tc := range []struct {
		name                        string
		status                      int
		mime, body, reason, message string
		unavailable                 bool
	}{
		{"forbidden", 403, "", "", "unavailable", "HTTP 403", true},
		{"limited", 429, "", "", "unavailable", "HTTP 429", false},
		{"unavailable", 503, "", "", "unavailable", "HTTP 503", false},
		{"transport", 0, "", "", "unavailable", httpclient.ErrTransport.Error(), false},
		{"no-content", 204, "", "", "http", "HTTP 204", false},
		{"invalid-mime", 200, "text/plain", page, "http", httpclient.ErrResponse.Error(), false},
		{"foreign", 200, "text/html", strings.ReplaceAll(page, "42", "43"), "extract", source.ErrMismatchedID.Error(), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := newPublicationQueue(t)
			q.client.Policy.MaxAttempts = 1
			step := retryStep{spacing: 4200, failures: 1}
			if tc.status == 429 {
				step.extension = 160_000
			}
			step.send = func(*http.Request) (*http.Response, error) {
				if tc.status == 0 {
					return nil, errors.New("private query")
				}
				r := reply(tc.status, tc.mime, tc.body)
				r.Header.Set("Retry-After", "60")
				return r, nil
			}
			checkRetryStep(t, q, step)
			q.finishedEvent(t, "failed", "WARN")
			if strings.Contains(q.log.String(), "private") || q.failure != tc.reason || q.check == nil || *q.check != (store.PageCheck{Message: tc.message, Unavailable: tc.unavailable}) {
				t.Fatal("неверный отказ", q.failure, q.check)
			}
		})
	}
}

func TestRetryBeforeSpacing(t *testing.T) {
	q := newPublicationQueue(t)
	q.client.Policy.BackoffBase = time.Second
	checkRetryStep(t, q, retryStep{send: retryResponse(503, ""), spacing: 4200, defers: 1})
	checkRetryDeadline(t, q, 101_000, "HTTP 503")
	q.ms, q.blocked = 101_000, 104_200
	checkRetryStep(t, q, retryStep{spacing: 4200, defers: 1})
	if q.deferred != 104_200 || q.deferredCheck != nil || q.work.Attempts != 1 {
		t.Fatal("попытка во время паузы", q.deferred, q.deferredCheck)
	}
	q.ms = 104_200
	checkRetryStep(t, q, retryStep{send: retryResponse(200, ""), spacing: 4200, publications: 1})
}

func TestGenericRetryAndRedirectAfterRestart(t *testing.T) {
	q := newPublicationQueue(t)
	q.pageURL = genericURL
	checkRetryStep(t, q, retryStep{send: retryResponse(429, "60"), spacing: 4200, extension: 160_000, defers: 1})
	checkRetryDeadline(t, q, 160_000, "HTTP 429")

	other := newPublicationQueue(t)
	other.pageURL = strings.Replace(genericURL, "notes.example", "other.example", 1)
	checkRetryStep(t, other, retryStep{spacing: 4200, publications: 1, send: func(*http.Request) (*http.Response, error) {
		return reply(200, "text/html", genericHead+genericBody), nil
	}})

	next := newPublicationQueue(t)
	next.pageURL, next.work, next.ms = genericURL, q.work, q.deferred
	next.work.RedirectURL, next.work.RedirectHops = "https://notes.example/posts/storage", 1
	checkRetryStep(t, next, retryStep{failures: 1})
	if e := next.finishedEvent(t, "failed", "WARN"); e["reason"] != "unsafe" || next.failure != "http" || next.check != nil || next.work.Attempts != 1 {
		t.Fatal("подмена перехода изменила проверку оригинала", e, next.check)
	}
}
