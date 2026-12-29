package worker

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jtprogru/afterlink/internal/httpclient"
	"github.com/jtprogru/afterlink/internal/store"
)

const redirected = "https://habr.com/en/articles/42/"

func checkInterruptedGET(t *testing.T, q *publicationQueue) {
	t.Helper()
	q.finishedEvent(t, "interrupted", "INFO")
	if q.claims != 1 || q.requests != 1 || q.work.Attempts != 1 || q.check != nil ||
		q.defers+q.failures+q.checkpoints+q.staged+q.published != 0 {
		t.Fatal("после отмены нельзя записывать результат или брать следующее задание", q.log.String())
	}
}

func TestRunShutdown(t *testing.T) {
	q := newPublicationQueue(t)
	ctx, cancel := context.WithCancel(q.ctx)
	defer cancel()
	q.send = func(r *http.Request) (*http.Response, error) {
		cancel()
		if r.URL.String() != original || !errors.Is(r.Context().Err(), context.Canceled) {
			t.Fatal("остановка не прервала GET оригинала")
		}
		return reply(200, "text/html", page), nil
	}
	if err := RunQueue(ctx, q, q.client); err != nil {
		t.Fatal(err)
	}
	checkInterruptedGET(t, q)
}

func TestRunShutdownTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := newPublicationQueue(t)
		// RunQueue использует срок вызывающего кода без дополнительной отсрочки.
		start := time.Now()
		ctx, cancel := context.WithTimeout(q.ctx, 5*time.Second)
		defer cancel()
		q.send = func(r *http.Request) (*http.Response, error) {
			<-r.Context().Done()
			if r.URL.String() != original || !errors.Is(r.Context().Err(), context.DeadlineExceeded) {
				t.Fatal("GET оригинала не прерван по сроку")
			}
			return nil, r.Context().Err()
		}
		if err := RunQueue(ctx, q, q.client); err != nil || time.Since(start) != 5*time.Second {
			t.Fatal("неверный срок остановки", time.Since(start), err)
		}
		checkInterruptedGET(t, q)
	})
}

func TestRedirect(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := newPublicationQueue(t)
		start := time.Now()
		q.ms, q.client.Now = start.UnixMilli(), time.Now
		q.client.Policy.MinDelay, q.client.Policy.MaxDelay = 8*time.Second, 8*time.Second
		q.client.Policy.MaxAttempts = 1
		q.send = func(r *http.Request) (*http.Response, error) {
			if q.requests == 1 {
				if r.URL.String() != original || q.work.Attempts != 1 || time.Since(start) != 0 {
					t.Fatal("неверный первый запрос")
				}
				q.blocked = q.ms + 8_000
				resp := reply(302, "", "")
				resp.Header.Set("Location", "/en/articles/42/?key=secret")
				return resp, nil
			}
			if r.URL.String() != redirected || time.Since(start) != 8*time.Second {
				t.Fatal("неверный переход", r.URL, time.Since(start))
			}
			return reply(200, "text/html", page), nil
		}
		q.once(t)
		q.finishedEvent(t, "published", "INFO")
		calls := q.events(t, "outbound.request")
		if len(calls) != 3 || calls[0]["http_status"] != 302.0 || calls[1]["reason"] != "waiting_gate" ||
			calls[1]["sent"] != false || calls[2]["http_status"] != 200.0 {
			t.Fatal("ожидался повторный допуск перед переходом", calls)
		}
		if q.requests != 2 || q.work.Attempts != 1 || q.defers+q.failures != 0 || q.checkpoints != 1 || q.staged != 1 || q.published != 1 {
			t.Fatal("переход должен завершить одну попытку публикацией", q.log.String())
		}
	})
}

func checkRedirectFailure(t *testing.T, q *publicationQueue, status int) {
	t.Helper()
	e := q.finishedEvent(t, "failed", "WARN")
	want := store.PageCheck{Message: httpclient.ErrResponse.Error()}
	if e["reason"] != "unsafe" || e["http_status"] != float64(status) || q.requests != 1 || q.work.Attempts != 1 ||
		q.failures != 1 || q.failure != "http" || q.check == nil || *q.check != want || q.defers+q.checkpoints+q.staged+q.published != 0 {
		t.Fatal("недопустимый переход", q.failure, q.check, q.log.String())
	}
}

func checkDeferredRedirect(t *testing.T, q *publicationQueue, hops int) {
	t.Helper()
	q.finishedEvent(t, "waiting_gate", "INFO")
	calls := q.events(t, "outbound.request")
	if len(calls) != 2 || calls[0]["sent"] != true || calls[1]["sent"] != false || calls[1]["reason"] != "waiting_gate" {
		t.Fatal("ожидался отказ в допуске после GET", calls)
	}
	if q.requests != 1 || q.defers != 1 || q.deferred != q.ms+60_000 || q.deferredCheck != nil ||
		q.work.RedirectURL != redirected || q.work.RedirectHops != hops || q.work.Attempts != 1 ||
		q.failures+q.checkpoints+q.staged+q.published != 0 {
		t.Fatal("потерян переход", hops, q.deferred, q.work.RedirectURL, q.work.RedirectHops)
	}
}

func TestRedirectAcrossRestart(t *testing.T) {
	q := newPublicationQueue(t)
	for hops, want := range []string{original, redirected, redirected, redirected} {
		q.client.Policy.MaxAttempts = 1
		q.send = func(r *http.Request) (*http.Response, error) {
			if r.URL.String() != want || q.work.Attempts != 1 || q.defers != 0 {
				t.Fatal("не продолжен переход", hops, r.URL)
			}
			q.blocked = q.ms + 60_000
			resp := reply(307, "", "")
			resp.Header.Set("Location", "/en/articles/42/?key=secret")
			return resp, nil
		}
		q.once(t)
		if hops == 3 {
			checkRedirectFailure(t, q, 307)
			return
		}
		checkDeferredRedirect(t, q, hops+1)
		next := newPublicationQueue(t)
		next.ms, next.work = q.deferred, q.work
		q = next
	}
}

func TestSubstackProfileRedirect(t *testing.T) {
	const profile = "https://substack.com/@writer/p-42"
	const post = "https://writer.substack.com/p/storage"
	const raw = `<link rel="canonical" href="` + post + `"><meta property="og:type" content="article">
		<script type="application/json" id="preloads-json">{"post":{"id":42,"canonical_url":"` + post + `"}}</script>
		<script type="application/ld+json">{"@type":"NewsArticle","url":"` + post + `","isAccessibleForFree":true}</script>
		<article class="newsletter-post"><div class="post-header"><h1 class="post-title">Хранение</h1></div>
		<div class="dt-post-body"><div class="available-content"><div class="body markup">
		<p>Перед началом переноса сохраните отдельно все файлы архива и проверьте, что они открываются без сети.</p>
		<p>После восстановления сравните содержимое последнего абзаца каждой статьи с оригиналом. Архив проверен.</p>
		</div></div></div></article>`
	for _, target := range []string{post, post + "-other", "https://other.substack.com/p/storage", post + "?x=1", "https://writer.substack.com/login", "https://writer.substack.com.example/p/storage"} {
		t.Run(target, func(t *testing.T) {
			q := newPublicationQueue(t)
			q.pageURL = profile
			q.send = func(r *http.Request) (*http.Response, error) {
				if q.requests == 1 && r.URL.String() == profile {
					resp := reply(302, "", "")
					resp.Header.Set("Location", target)
					return resp, nil
				}
				if q.requests != 2 || r.URL.String() != target {
					t.Fatal("неверный переход", r.URL)
				}
				return reply(200, "text/html", raw), nil
			}
			q.once(t)
			switch target {
			case post:
				if q.requests != 2 || q.work.Attempts != 1 || q.published != 1 || !strings.Contains(string(q.markdown), "Архив проверен") {
					t.Fatalf("GET: %d, опубликовано: %d, ошибка: %s %+v", q.requests, q.published, q.failure, q.check)
				}
			case post + "-other":
				if q.requests != 2 || q.failure != "extract" || q.checkpoints != 0 {
					t.Fatal("HTML не соответствует конечному адресу", q.requests, q.failure)
				}
			default:
				checkRedirectFailure(t, q, 302)
			}
		})
	}
}

func TestRedirectRejected(t *testing.T) {
	for _, loc := range []string{"", "/ru/articles/43/", "https://business.habr.com/ru/publications/42/", "/../ru/articles/42/", "/%2e/ru/articles/42/", "/./ru/articles/42/", "https://habr.com:443/ru/articles/42/", "http://habr.com/ru/articles/42/", "https://127.0.0.1/ru/articles/42/"} {
		t.Run(loc, func(t *testing.T) {
			q := newPublicationQueue(t)
			q.send = func(r *http.Request) (*http.Response, error) {
				if r.URL.String() != original || q.requests != 1 {
					t.Fatal("лишний GET", r.URL)
				}
				resp := reply(302, "", "")
				resp.Header.Set("Location", loc)
				return resp, nil
			}
			q.once(t)
			checkRedirectFailure(t, q, 302)
		})
	}
}

func TestRedirectInterruptedReservation(t *testing.T) {
	q := newPublicationQueue(t)
	q.client.Policy.MaxAttempts = 1
	q.send = func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != original {
			t.Fatal("ожидался оригинал", r.URL)
		}
		q.blocked = 160_000
		resp := reply(301, "", "")
		resp.Header.Set("Location", "/en/articles/42/")
		return resp, nil
	}
	q.once(t)
	checkDeferredRedirect(t, q, 1)
	q.ms = q.deferred
	ctx, cancel := context.WithCancel(q.ctx)
	defer cancel()
	q.send = func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != redirected {
			t.Fatal("не продолжен переход", r.URL)
		}
		cancel()
		return nil, r.Context().Err()
	}
	if taken, err := WorkOnce(ctx, q, q.client); !taken || !errors.Is(err, context.Canceled) {
		t.Fatal(taken, err)
	}
	if q.claims != 2 || q.requests != 2 || q.work.Attempts != 1 || q.defers != 1 || q.failures+q.checkpoints+q.staged+q.published != 0 {
		t.Fatal("прерванный переход изменил задание", q.log.String())
	}

	// После допуска PostgreSQL возвращает потраченную попытку без списанного перехода.
	next := newPublicationQueue(t)
	next.client.Policy.MaxAttempts = 1
	next.ms, next.work.Attempts = q.ms+60_000, q.work.Attempts
	next.once(t)
	next.finishedEvent(t, "failed", "WARN")
	if next.failures != 1 || next.failure != "http" || next.check != nil || next.requests+next.defers+next.checkpoints+next.staged+next.published != 0 {
		t.Fatal("исчерпанная попытка не должна повторять запрос", next.log.String())
	}
}
