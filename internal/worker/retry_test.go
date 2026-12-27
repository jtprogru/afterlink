package worker

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jtprogru/afterlink/internal/archive"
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

type fixture struct {
	*testing.T
	*store.Store
	client *httpclient.Client
	dir    string
	id     source.ArticleID
	ms     int64
	calls  []string
	send   transport
	logs   strings.Builder
}

func (f *fixture) check(err error) {
	f.Helper()
	if err != nil {
		f.Fatal(err)
	}
}

func setup(t *testing.T) *fixture {
	t.Helper()
	return setupURL(t, original)
}

func setupURL(t *testing.T, raw string) *fixture {
	t.Helper()
	f := &fixture{T: t, ms: 100_000}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	f.check(err)
	f.dir = filepath.Join(dir, "library")
	f.check(store.Init(t.Context(), f.dir))
	f.client = &httpclient.Client{Policy: httpclient.DefaultPolicy(), Now: func() time.Time { return time.UnixMilli(f.ms) }, Random: func(lo, hi int64) int64 { return lo }, Transport: transport(func(r *http.Request) (*http.Response, error) {
		if f.send == nil || r.Method != http.MethodGet {
			t.Errorf("неожиданный запрос")
			return nil, errors.New("неожиданный запрос")
		}
		f.calls = append(f.calls, r.URL.String())
		return f.send(r)
	})}
	f.restart()
	t.Cleanup(func() { f.check(f.Close()) })
	a, err := source.Resolve(raw)
	f.check(err)
	f.id, _, err = f.AddArticle(f.Context(), a, f.ms)
	f.check(err)
	return f
}

func (f *fixture) restart() {
	if f.Store != nil {
		f.check(f.Close())
	}
	s, err := store.Open(f.Context(), f.dir, false)
	f.check(err)
	f.Store, f.client.Store = s, s
}

func (f *fixture) enqueue(operation string) int64 {
	f.Helper()
	id, err := f.Enqueue(f.Context(), f.id, operation, 0, 0, f.ms)
	f.check(err)
	return id
}

func (f *fixture) once() string {
	f.Helper()
	result, err := New(f.Store, f.client).Once(f.Context())
	f.check(err)
	if result == "" {
		f.Fatal("нет результата")
	}
	return result
}

func (f *fixture) job(id int64, state string, attempts int) int64 {
	f.Helper()
	var got string
	var n int
	var next int64
	f.check(f.DB.QueryRow(`SELECT state,attempts,next_at FROM jobs WHERE id=?`, id).Scan(&got, &n, &next))
	if got != state || attempts != n {
		f.Fatalf("job %d: %s (%d), нужно %s (%d)", id, got, n, state, attempts)
	}
	return next
}

func (f *fixture) current() store.Snapshot {
	f.Helper()
	s, err := store.GetSnapshot(f.Context(), f.DB, f.id, 0)
	f.check(err)
	return s
}

func (f *fixture) number(query string) int64 {
	f.Helper()
	var n int64
	f.check(f.DB.QueryRow(query).Scan(&n))
	return n
}

func TestCheckAndJobRollbackTogether(t *testing.T) {
	for _, status := range []int{503, 403} {
		f := setup(t)
		id := f.enqueue("process")
		f.send = func(*http.Request) (*http.Response, error) {
			r := reply(status, "", "")
			r.Header.Set("Retry-After", "600")
			return r, nil
		}
		_, err := f.Writer.Exec(`CREATE TRIGGER stop_transition BEFORE UPDATE OF state ON jobs WHEN NEW.state IN ('retry_wait','failed') BEGIN SELECT RAISE(ABORT,'rollback'); END`)
		f.check(err)

		if _, err = New(f.Store, f.client).Once(f.observe(t.Context())); err == nil {
			t.Fatal("missing transition error")
		}
		f.finished("storage_error", "ERROR")
		f.job(id, "running", 1)
		if f.number(`SELECT count(*) FROM articles WHERE checked_at IS NOT NULL OR unavailable_since IS NOT NULL`) != 0 {
			t.Errorf("HTTP %d: partial commit", status)
		}
	}
}

func TestRetryAfterRestart(t *testing.T) {
	f := setup(t)
	job := f.enqueue("process")
	f.send = func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != original {
			t.Error("чужая статья")
		}
		f.job(job, "running", len(f.calls))
		if len(f.calls) == 1 {
			return reply(503, "", ""), nil
		}
		return reply(200, "text/html; charset=utf-8", page), nil
	}
	f.once()
	if f.job(job, "retry_wait", 1) != 105_000 || f.number(`SELECT until FROM http_limits`) != 104_200 || f.number(`SELECT count(*) FROM articles WHERE checked_at=100000 AND check_error='HTTP 503' AND unavailable_since IS NULL`) != 1 {
		t.Fatal("неверный срок или проверка")
	}
	entries, err := os.ReadDir(filepath.Join(f.dir, "objects"))
	f.check(err)
	if len(entries) != 0 {
		t.Fatal("файлы до успеха")
	}
	f.restart()
	f.ms = 104_900
	f.once()
	f.job(job, "retry_wait", 1)
	f.ms = 105_000
	f.once()
	f.job(job, "succeeded", 2)
	s := f.current()
	h, err := archive.ReadVerified(t.Context(), f.dir, s.HTML)
	f.check(err)
	md, err := archive.ReadVerified(t.Context(), f.dir, s.MD)
	f.check(err)
	if string(h) != page || !strings.Contains(string(md), "Тело публикации") || s.HTML.HTMLOrigin != "auto" || f.number(`SELECT count(*) FROM articles WHERE checked_at=105000 AND check_error IS NULL AND status='saved'`) != 1 {
		t.Fatal("нет проверенной пары")
	}
	f.ms += 60_000
	f.once()
	if len(f.calls) != 2 || f.number(`SELECT heartbeat_at FROM worker_status`) != f.ms {
		t.Fatal("лишний GET или нет сигнала")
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
			f := setup(t)
			id := f.enqueue("process")
			f.client.Random = func(lo, hi int64) int64 { return lo + (hi-lo)*tc.part/2 }
			f.send = func(*http.Request) (*http.Response, error) { return reply(503, "", ""), nil }
			f.once()
			if f.job(id, "retry_wait", 1) != tc.first || f.number(`SELECT until FROM http_limits`) != tc.until {
				t.Fatal("первый срок")
			}
			f.ms = tc.first
			f.once()
			if f.job(id, "retry_wait", 2) != tc.second {
				t.Fatal("второй срок")
			}
		})
	}
}

func TestRetryReducedBudget(t *testing.T) {
	f := setup(t)
	id := f.enqueue("process")
	f.send = func(*http.Request) (*http.Response, error) { return reply(503, "", ""), nil }
	f.once()
	f.restart()
	f.client.Policy.MaxAttempts = 1
	f.send = nil
	f.ms = 104999
	f.once()
	f.job(id, "retry_wait", 1)
	f.ms = 105000
	f.once()
	f.job(id, "failed", 1)
	if f.number(`SELECT source_failure FROM jobs`) != 0 || f.number(`SELECT checked_at FROM articles`) != 100000 {
		t.Fatal("вымышленный отказ источника")
	}
}

func TestRetryThrottled(t *testing.T) {
	f := setup(t)
	id := f.enqueue("process")
	f.check(f.Write(f.Context(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO http_limits VALUES('habr.com',160000,'rate_limit')`)
		return err
	}))
	f.once()
	if f.job(id, "retry_wait", 0) != 160000 || f.number(`SELECT checked_at IS NULL FROM articles`) != 1 {
		t.Fatal("попытка до разрешения")
	}
	if idle := f.once(); !strings.Contains(idle, "habr.com до 1970-01-01T00:02:40Z") {
		t.Fatal("не указан сайт с ограничением:", idle)
	}
}

func TestCancellationDuringGET(t *testing.T) {
	f := setup(t)
	id := f.enqueue("process")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	f.send = func(r *http.Request) (*http.Response, error) { cancel(); return nil, r.Context().Err() }
	_, err := New(f.Store, f.client).Once(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("отмена: %v", err)
	}
	f.job(id, "running", 1)
	if f.number(`SELECT checked_at IS NULL FROM articles`) != 1 {
		t.Fatal("ложный отказ источника")
	}
}

func TestRetryAfterCancelledResponse(t *testing.T) {
	f := setup(t)
	id := f.enqueue("process")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	f.send = func(*http.Request) (*http.Response, error) {
		r := reply(503, "", "")
		r.Header.Set("Retry-After", "3600")
		cancel()
		return r, nil
	}

	if _, err := New(f.Store, f.client).Once(f.observe(ctx)); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	e := f.finished("retry_wait", "WARN")
	if e["next_at"] != deadline(3_700_000) || e["http_status"] != 503.0 || e["attempts_used"] != 1.0 {
		t.Fatal("не отмечен зафиксированный повтор")
	}
	f.restart()
	if f.job(id, "retry_wait", 1) != 3_700_000 || f.number(`SELECT until FROM http_limits`) != 104_200 {
		t.Fatal("503 должен отложить только задание")
	}
	f.ms, f.send = 3_699_999, nil
	f.once()
	f.ms++
	f.send = func(*http.Request) (*http.Response, error) { return reply(200, "text/html", page), nil }
	f.once()
	f.job(id, "succeeded", 2)
}

func TestRetrySourceFailures(t *testing.T) {
	for _, tc := range []struct {
		name                       string
		status                     int
		mime, body                 string
		sourceFailure, unavailable bool
	}{
		{"forbidden", 403, "", "", true, true},
		{"limited", 429, "", "", true, false},
		{"unavailable", 503, "", "", true, false},
		{"transport", 0, "", "", true, false},
		{"no-content", 204, "", "", false, false},
		{"invalid-mime", 200, "text/plain", page, false, false},
		{"foreign", 200, "text/html", strings.ReplaceAll(page, "42", "43"), false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setup(t)
			f.browser(page)
			f.once()
			snap := f.current()
			id := f.enqueue("refresh")
			f.client.Policy.MaxAttempts = 1
			f.send = func(*http.Request) (*http.Response, error) {
				if tc.status == 0 {
					return nil, errors.New("private query")
				}
				r := reply(tc.status, tc.mime, tc.body)
				r.Header.Set("Retry-After", "60")
				return r, nil
			}
			result := f.once()
			f.job(id, "failed", 1)
			if strings.Contains(result, "private") || f.current().ID != snap.ID || (f.number(`SELECT source_failure FROM jobs ORDER BY id DESC LIMIT 1`) == 1) != tc.sourceFailure || (f.number(`SELECT unavailable_since IS NOT NULL FROM articles`) == 1) != tc.unavailable || (f.number(`SELECT has_error FROM library`) == 1) == tc.sourceFailure {
				t.Fatal("неверный отказ", result)
			}
			if (f.number(`SELECT until FROM http_limits`) == 160000) != (tc.status == 429) {
				t.Fatal("неверная пауза группы")
			}
		})
	}
}

func TestRetryBeforeSpacing(t *testing.T) {
	f := setup(t)
	id := f.enqueue("process")
	f.client.Policy.BackoffBase = time.Second
	f.send = func(*http.Request) (*http.Response, error) { return reply(503, "", ""), nil }
	f.once()
	if f.job(id, "retry_wait", 1) != 101000 {
		t.Fatal("пауза группы подменила срок задания")
	}
	f.ms = 101000
	f.send = nil
	f.once()
	if f.job(id, "retry_wait", 1) != 104200 || f.number(`SELECT checked_at FROM articles`) != 100000 {
		t.Fatal("попытка во время паузы")
	}
	f.ms = 104200
	f.send = func(*http.Request) (*http.Response, error) { return reply(200, "text/html", page), nil }
	f.once()
	f.job(id, "succeeded", 2)
}

func TestGenericRetryAndRedirectAfterRestart(t *testing.T) {
	f := setupURL(t, genericURL)
	first := f.enqueue("process")
	other, err := source.Resolve(strings.Replace(genericURL, "notes.example", "other.example", 1))
	f.check(err)
	_, _, err = f.AddArticle(t.Context(), other, f.ms)
	f.check(err)
	second, err := f.Enqueue(t.Context(), other.ArticleID(), "process", 0, 0, f.ms)
	f.check(err)
	f.send = func(r *http.Request) (*http.Response, error) {
		if r.URL.String() == other.URL {
			return reply(200, "text/html", genericHead+genericBody), nil
		}
		resp := reply(429, "", "")
		resp.Header.Set("Retry-After", "60")
		return resp, nil
	}
	f.once()
	until := f.job(first, "retry_wait", 1)
	if until != f.ms+60_000 || f.number(`SELECT until FROM http_limits WHERE key='notes.example'`) != until {
		t.Fatal("потеряна пауза хоста")
	}
	f.once()
	f.job(second, "succeeded", 1)
	_, err = f.Writer.Exec(`UPDATE jobs SET redirect_url='https://notes.example/posts/storage',redirect_hops=1 WHERE id=?`, first)
	f.check(err)
	f.restart()
	f.ms, f.send = until, nil
	f.once()
	f.job(first, "failed", 1)
	card, err := f.Card(t.Context(), f.id)
	f.check(err)
	if card.Address.URL != genericURL || card.CheckError != "HTTP 429" || card.UnavailableSince != nil || len(f.calls) != 2 {
		t.Fatal("подмена перехода изменила адрес или проверку оригинала")
	}
}
