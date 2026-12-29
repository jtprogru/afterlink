package worker

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jtprogru/afterlink/internal/article"
	"github.com/jtprogru/afterlink/internal/httpclient"
	"github.com/jtprogru/afterlink/internal/logging"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

type publicationQueue struct {
	ctx                                              context.Context
	log                                              strings.Builder
	work                                             store.Work
	check, deferredCheck                             *store.PageCheck
	defers, failures, saves                          int
	imageReads                                       []string
	html, markdown                                   []byte
	meta                                             source.Metadata
	ms, blocked, deferred, extended                  int64
	claims, requests, checkpoints, staged, published int
	failure, cached, saved, pageURL                  string
	raw                                              []byte
	finished, incomplete, cancelled                  bool
	replacement                                      int64
	checkpointErr                                    error
	transitionErr, imageErr, saveErr                 error
	client                                           *httpclient.Client
	send                                             transport
}

func newPublicationQueue(t *testing.T) *publicationQueue {
	q := &publicationQueue{pageURL: original, ms: 100_000, work: store.Work{Publication: store.Publication{Operation: "job", Token: "PRIVATE", JobID: 7, BatchID: 9}}}
	q.ctx = logging.WithLogger(logging.WithWorkerStats(t.Context()), slog.New(slog.NewJSONHandler(&q.log, &slog.HandlerOptions{Level: slog.LevelDebug})))
	q.client = &httpclient.Client{
		Policy: httpclient.DefaultPolicy(), Now: func() time.Time { return time.UnixMilli(q.ms) },
		Random: func(lo, hi int64) int64 { return lo },
		Transport: transport(func(r *http.Request) (*http.Response, error) {
			if q.send == nil || r.Method != http.MethodGet {
				t.Fatal("неожиданный запрос")
			}
			q.requests++
			return q.send(r)
		}),
	}
	return q
}

func (q *publicationQueue) ClaimWork(_ context.Context, ms int64) (store.Work, bool, error) {
	q.claims++
	if ms != q.ms {
		return store.Work{}, false, store.ErrInvalid
	}
	return q.work, ms >= q.deferred, nil
}

func (q *publicationQueue) DownloadSource(_ context.Context, j store.Publication) (source.Address, []byte, error) {
	if j != q.work.Publication || q.work.ImagesOnly {
		return source.Address{}, nil, store.ErrInvalid
	}
	a, err := source.Resolve(q.pageURL)
	return a, q.raw, err
}

func (q *publicationQueue) ImageSource(_ context.Context, j store.Publication) (source.Address, []byte, error) {
	if j != q.work.Publication || !q.work.ImagesOnly {
		return source.Address{}, nil, store.ErrInvalid
	}
	if q.imageErr != nil {
		return source.Address{}, nil, q.imageErr
	}
	a, err := source.Resolve(q.pageURL)
	return a, q.raw, err
}

type publicationGate struct {
	q       *publicationQueue
	attempt int
}

func (q *publicationQueue) PageGate(_ store.Publication, attempt int) httpclient.Gate {
	return publicationGate{q, attempt}
}

func (q *publicationQueue) HTTPGate(store.Publication) httpclient.Gate { return publicationGate{q, 0} }

func (g publicationGate) Reserve(_ context.Context, _ []string, now func() int64, _ int64) (int64, error) {
	if g.q.blocked > now() {
		return g.q.blocked, nil
	}
	if g.attempt != 0 {
		if g.attempt != g.q.work.Attempts+1 {
			return 0, store.ErrConflict
		}
		g.q.work.Attempts++
	}
	return 0, nil
}

func (g publicationGate) Extend(_ context.Context, _ []string, until int64) error {
	g.q.extended = until
	return nil
}

func (q *publicationQueue) DeferDownload(ctx context.Context, j store.Publication, until int64, url string, hops int, check *store.PageCheck) (bool, error) {
	q.defers++
	if j != q.work.Publication {
		return false, store.ErrInvalid
	}
	q.deferredCheck = check
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if q.transitionErr != nil || q.cancelled {
		return q.cancelled, q.transitionErr
	}
	q.check = check
	q.deferred, q.work.RedirectURL, q.work.RedirectHops = until, url, hops
	return false, nil
}

func (q *publicationQueue) FailDownload(_ context.Context, j store.Publication, reason string, check *store.PageCheck) error {
	q.failures++
	if j != q.expectedPublication() {
		return store.ErrInvalid
	}
	q.failure, q.check = reason, check
	return q.transitionErr
}

func (q *publicationQueue) CheckpointHTML(_ context.Context, j store.Publication, raw []byte, meta source.Metadata) (store.Publication, error) {
	q.checkpoints++
	q.html, q.meta = raw, meta
	if j != q.work.Publication || q.checkpoints <= q.staged {
		return j, store.ErrInvalid
	}
	return q.expectedPublication(), q.checkpointErr
}

func (q *publicationQueue) CachedImage(_ context.Context, _ store.Publication, hash string) (int64, error) {
	q.imageReads = append(q.imageReads, hash)
	if hash == q.cached {
		return int64(len(png)), nil
	}
	return 0, nil
}

func (q *publicationQueue) SaveImage(_ context.Context, _ store.Publication, hash string, data []byte, mime string) error {
	q.saves++
	if string(data) != png || mime != "image/png" {
		return store.ErrInvalid
	}
	if hash == article.ImageHash(imageURL) && q.saveErr != nil {
		return q.saveErr
	}
	q.saved = hash
	return nil
}

func (q *publicationQueue) FinishImages(_ context.Context, _ store.Publication, incomplete bool) error {
	q.finished, q.incomplete = true, incomplete
	return q.transitionErr
}

func (q *publicationQueue) StageMarkdown(_ context.Context, j store.Publication, md []byte, incomplete bool) error {
	if len(md) == 0 || q.checkpoints != q.staged+1 || j != q.expectedPublication() {
		return store.ErrInvalid
	}
	q.staged++
	q.markdown = md
	q.incomplete = incomplete
	return nil
}

func (q *publicationQueue) expectedPublication() store.Publication {
	j := q.work.Publication
	if q.replacement > 0 {
		j.JobID = q.replacement
	}
	return j
}

func (q *publicationQueue) Publish(_ context.Context, j store.Publication) (int64, error) {
	q.published++
	if q.published != q.staged || j != q.expectedPublication() {
		return 0, store.ErrInvalid
	}
	return 42, q.transitionErr
}

func (q *publicationQueue) once(t *testing.T) {
	t.Helper()
	before := q.claims
	if taken, err := WorkOnce(q.ctx, q, q.client); err != nil || !taken || q.claims != before+1 {
		t.Fatal("ожидалось одно задание", taken, err, q.claims-before)
	}
}

func (q *publicationQueue) events(t *testing.T, name string) []map[string]any {
	t.Helper()
	var events []map[string]any
	for line := range strings.Lines(q.log.String()) {
		var e map[string]any
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatal(err)
		}
		if strings.Count(line, `"job_id":`) > 1 || strings.Count(line, `"component":`) != 1 || e["event"] == nil {
			t.Fatal("неверные ключи события", line)
		}
		for _, private := range []string{"notes.example", "habr.com", "utm_source", "PRIVATE", "secret", "rollback", "сбой публикации", `"article"`, `"article_id"`, `"token"`} {
			if strings.Contains(line, private) {
				t.Fatal("утечка в журнале очереди")
			}
		}
		if e["event"] == name {
			events = append(events, e)
		}
	}
	return events
}

func (q *publicationQueue) finishedEvent(t *testing.T, outcome, level string) map[string]any {
	t.Helper()
	events := q.events(t, "job.finished")
	claims := q.events(t, "job.claimed")
	if len(events) != 1 || len(claims) != 1 || events[0]["batch_id"] != claims[0]["batch_id"] ||
		q.replacement == 0 && events[0]["job_id"] != claims[0]["job_id"] ||
		(outcome == "published") != (events[0]["snapshot_id"] != nil) ||
		(outcome == "retry_wait" || outcome == "waiting_gate") != (events[0]["next_at"] != nil) ||
		events[0]["component"] != "queue" || events[0]["outcome"] != outcome || events[0]["level"] != level || events[0]["duration_ms"] == nil {
		t.Fatalf("ожидался один исход %s (%s): %s", outcome, level, q.log.String())
	}
	return events[0]
}

func (q *publicationQueue) summary(t *testing.T) map[string]any {
	t.Helper()
	logging.Stats(q.ctx).Report(q.ctx, false)
	events := q.events(t, "worker.summary")
	if len(events) != 1 {
		t.Fatal(events)
	}
	return events[0]
}

func TestWorkOnceRetry(t *testing.T) {
	for _, tc := range []struct {
		name            string
		status          int
		after           string
		until, extended int64
	}{
		{"timeout", 408, "", 110_000, 0},
		{"limited", 429, "60", 160_000, 160_000},
		{"unavailable", 503, "60", 160_000, 0},
		{"gateway", 502, "", 110_000, 0},
		{"network", 0, "", 110_000, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := newPublicationQueue(t)
			q.work.Attempts = 1
			q.send = func(*http.Request) (*http.Response, error) {
				if tc.status == 0 {
					return nil, io.ErrUnexpectedEOF
				}
				r := reply(tc.status, "", "")
				r.Header.Set("Retry-After", tc.after)
				return r, nil
			}
			q.once(t)
			e := q.finishedEvent(t, "retry_wait", "WARN")
			if e["next_at"] != deadline(tc.until) || e["attempts_used"] != 2.0 || e["max_attempts"] != 3.0 ||
				tc.status > 0 && e["http_status"] != float64(tc.status) || tc.status == 0 && e["http_status"] != nil {
				t.Fatal(e)
			}
			if q.deferred != tc.until || q.extended != tc.extended || q.work.Attempts != 2 || q.failure != "" || q.requests != 1 {
				t.Fatal("неверный повтор", q.deferred, q.extended, q.work.Attempts, q.failure, q.requests)
			}
			if taken, err := WorkOnce(q.ctx, q, q.client); taken || err != nil || q.requests != 1 || q.claims != 2 {
				t.Fatal("нет доступных заданий", taken, err)
			}
		})
	}
}

func TestWorkOnceRetryAfterCancellation(t *testing.T) {
	q := newPublicationQueue(t)
	ctx, cancel := context.WithCancel(q.ctx)
	defer cancel()
	q.send = func(*http.Request) (*http.Response, error) {
		r := reply(503, "", "")
		r.Header.Set("Retry-After", "3600")
		cancel()
		return r, nil
	}
	if _, err := WorkOnce(ctx, q, q.client); !errors.Is(err, context.Canceled) || q.deferred != 3_700_000 || q.extended != 0 || q.check == nil || q.check.Message != "HTTP 503" {
		t.Fatal("потерян срок повтора задания", err, q.deferred, q.check)
	}
	if summary := q.summary(t); summary["deferred"] != 1.0 {
		t.Fatal(summary)
	}
	if e := q.finishedEvent(t, "retry_wait", "WARN"); e["next_at"] != deadline(q.deferred) || e["http_status"] != 503.0 {
		t.Fatal(e)
	}
}

func TestWorkOnceWriteOutcome(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		status                int
		outcome, level, stage string
		err                   error
	}{
		{"batch stopped", 503, "cancelled", "INFO", "", nil},
		{"gate stopped", 0, "cancelled", "INFO", "", nil},
		{"defer", 503, "storage_error", "ERROR", "defer", errors.New("PRIVATE")},
		{"fail", 403, "storage_error", "ERROR", "fail", store.ErrDatabase},
		{"publish", 200, "storage_error", "ERROR", "publish", store.ErrBucket},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := newPublicationQueue(t)
			q.cancelled = tc.err == nil
			q.transitionErr = tc.err
			if tc.status == 0 {
				q.blocked = q.ms + 60000
			}
			q.send = func(*http.Request) (*http.Response, error) { return reply(tc.status, "text/html", page), nil }
			if taken, err := WorkOnce(q.ctx, q, q.client); !taken || !errors.Is(err, tc.err) {
				t.Fatal(taken, err)
			}
			e := q.finishedEvent(t, tc.outcome, tc.level)
			if e["next_at"] != nil || e["snapshot_id"] != nil || tc.err != nil && (e["stage"] != tc.stage || e["reason"] == nil) {
				t.Fatal(e)
			}
			summary := q.summary(t)
			if summary["queue_checks"] != 1.0 || summary["claimed"] != 1.0 ||
				summary["failed"] != 0.0 || summary["published"] != 0.0 || summary["deferred"] != 0.0 {
				t.Fatal(summary)
			}
		})
	}
}

func TestWorkOnceReplacement(t *testing.T) {
	for _, writeErr := range []error{nil, store.ErrBucket} {
		q := newPublicationQueue(t)
		q.replacement = 11
		q.checkpointErr = writeErr
		q.send = func(r *http.Request) (*http.Response, error) {
			if r.URL.String() == imageURL {
				return reply(200, "image/png", png), nil
			}
			return reply(200, "text/html", illustrated(imageURL)), nil
		}
		if taken, err := WorkOnce(q.ctx, q, q.client); !taken || !errors.Is(err, writeErr) {
			t.Fatal(taken, err)
		}
		outcome, level := "published", "INFO"
		if writeErr != nil {
			outcome, level = "storage_error", "ERROR"
		}
		e := q.finishedEvent(t, outcome, level)
		claimed := q.events(t, "job.claimed")[0]
		replaced := q.events(t, "job.replaced")
		if claimed["job_id"] != 7.0 || claimed["batch_id"] != 9.0 || claimed["attempts_used"] != 0.0 ||
			len(replaced) != 1 || replaced[0]["previous_job_id"] != 7.0 || replaced[0]["job_id"] != 11.0 ||
			e["job_id"] != 11.0 || e["batch_id"] != 9.0 || (e["snapshot_id"] == 42.0) != (writeErr == nil) {
			t.Fatal(q.log.String())
		}
		stages := q.events(t, "job.stage")
		want := []string{"load", "fetch", "extract", "checkpoint", "convert", "images", "stage_markdown", "publish"}
		if writeErr != nil {
			want = want[:4]
		}
		if len(stages) != len(want) || stages[0]["source"] != "site" || stages[1]["bytes"] != float64(len(illustrated(imageURL))) {
			t.Fatal(stages)
		}
		for i, stage := range stages {
			if stage["level"] != "DEBUG" || stage["stage"] != want[i] || stage["duration_ms"] == nil || (stage["job_id"] == 11.0) != (i >= 3) || stage["snapshot_id"] != nil {
				t.Fatal(stage)
			}
		}
		outbound := q.events(t, "outbound.request")
		if len(outbound) != q.requests || len(outbound) == 0 || outbound[0]["job_id"] != 7.0 || writeErr == nil && (len(outbound) != 2 || outbound[1]["job_id"] != 11.0) {
			t.Fatal(outbound)
		}
	}
}

func TestWorkOnceRedirectAfterPause(t *testing.T) {
	q := newPublicationQueue(t)
	q.client.Policy.MaxAttempts = 1
	q.blocked = 101_000
	q.once(t)
	if q.deferred != q.blocked || q.work.Attempts != 0 || q.requests != 0 {
		t.Fatal("ожидание группы израсходовало попытку")
	}
	q.ms = q.deferred
	q.send = func(*http.Request) (*http.Response, error) {
		q.blocked = q.ms + 60_000
		r := reply(307, "", "")
		r.Header.Set("Location", "/en/articles/42/?key=secret")
		return r, nil
	}
	q.once(t)
	const next = "https://habr.com/en/articles/42/"
	if q.deferred != q.blocked || q.work.RedirectURL != next || q.work.RedirectHops != 1 || q.work.Attempts != 1 || q.requests != 1 {
		t.Fatal("не сохранён безопасный переход")
	}
	q.ms = q.deferred
	q.send = func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != next {
			t.Fatal("не продолжен переход")
		}
		return reply(200, "text/html", page), nil
	}
	q.once(t)
	events := q.events(t, "job.finished")
	if len(events) != 3 || events[0]["outcome"] != "waiting_gate" || events[0]["attempts_used"] != 0.0 || events[0]["next_at"] != deadline(101000) ||
		events[1]["outcome"] != "waiting_gate" || events[1]["attempts_used"] != 1.0 ||
		events[2]["outcome"] != "published" || events[2]["snapshot_id"] != 42.0 || events[2]["attempts_used"] != 1.0 {
		t.Fatal(events)
	}
	if summary := q.summary(t); summary["deferred"] != 2.0 || summary["published"] != 1.0 {
		t.Fatal(summary)
	}
	if q.work.Attempts != 1 || q.requests != 2 || q.published != 1 || q.checkpoints != 1 || q.staged != 1 {
		t.Fatal("нет публикации на последней попытке")
	}
}

func TestWorkOnceRedirectRetry(t *testing.T) {
	q := newPublicationQueue(t)
	q.work.Attempts, q.work.RedirectHops, q.work.RedirectURL = 2, 1, original
	q.send = func(*http.Request) (*http.Response, error) { return reply(503, "", ""), nil }
	q.once(t)
	if q.deferred != 110_000 || q.work.RedirectHops != 0 || q.work.RedirectURL != "" || q.work.Attempts != 2 {
		t.Fatal("новая попытка не должна продолжать переход")
	}
	q.ms = q.deferred
	q.send = func(*http.Request) (*http.Response, error) { return reply(429, "", ""), nil }
	q.once(t)
	events := q.events(t, "job.finished")
	if len(events) != 2 || events[1]["outcome"] != "failed" || events[1]["attempts_used"] != 3.0 || events[1]["http_status"] != 429.0 || events[1]["next_at"] != nil {
		t.Fatal(events)
	}
	if q.failure != "unavailable" || q.extended != 130_000 || q.work.Attempts != 3 || q.deferred != q.ms {
		t.Fatal("предел попыток или пауза группы потеряны")
	}
}

func TestWorkOnceSourceFailure(t *testing.T) {
	for status, want := range map[int]string{401: "unavailable", 403: "unavailable", 404: "unavailable", 503: "unavailable", 400: "http", 200: "extract"} {
		q := newPublicationQueue(t)
		q.client.Policy.MaxAttempts = 1
		q.send = func(*http.Request) (*http.Response, error) {
			return reply(status, "text/html", "<p>Not an article</p>"), nil
		}
		q.once(t)
		if q.check == nil || q.check.Message == "" || q.check.Unavailable != unavailableStatus(status) {
			t.Errorf("HTTP %d: не записан результат проверки оригинала", status)
		}
		if e := q.finishedEvent(t, "failed", "WARN"); e["http_status"] != float64(status) || e["next_at"] != nil || e["snapshot_id"] != nil || e["reason"] != want {
			t.Fatal(e)
		}
		if summary := q.summary(t); summary["failed"] != 1.0 {
			t.Fatal(summary)
		}
		if q.failure != want {
			t.Errorf("HTTP %d: %s, нужно %s", status, q.failure, want)
		}
	}
}

func TestHabrBusinessPublication(t *testing.T) {
	const url = "https://business.habr.com/ru/publications/620/"
	const raw = `<link rel="canonical" href="` + url + `"><meta property="og:url" content="` + url + `">
		<article><a class="tm-user-info__username">Компания</a><time datetime="2026-12-29T14:52:36Z"></time>
		<h1>Видеокурс</h1><div id="post-content-body"><p>Первый урок</p><img src="` + imageURL + `"></div></article>
		<section><h2>Другие публикации</h2><article>Анонс</article></section>`
	q := newPublicationQueue(t)
	q.pageURL = url
	q.send = func(r *http.Request) (*http.Response, error) {
		switch r.URL.String() {
		case url:
			return reply(200, "text/html", raw), nil
		case imageURL:
			return reply(200, "image/png", png), nil
		default:
			t.Fatal("посторонний запрос", r.URL)
			return nil, nil
		}
	}
	q.once(t)
	if q.requests != 2 || q.published != 1 || q.incomplete || q.saved != article.ImageHash(imageURL) ||
		q.meta.Title != "Видеокурс" || q.meta.Author != "Компания" || q.meta.PublishedAt != "2026-12-29T14:52:36Z" ||
		!strings.Contains(string(q.markdown), "Первый урок") || strings.Contains(string(q.markdown), "Анонс") {
		t.Fatal(q.failure, q.meta, string(q.markdown))
	}
}

func TestBlogPublications(t *testing.T) {
	const image = "https://atlassianblog.wpengine.com/wp-content/uploads/diagram.png"
	const reddit = "https://www.reddit.com/r/Example/comments/1abcdef/example_post/"
	for _, tc := range []struct {
		url, container string
		images         int
	}{
		{genericURL, "entry-content", 1},
		{"https://stackabuse.com/example-post/", "content", 0},
		{"https://www.atlassian.com/blog/bitbucket/example-post", "entry-content wp-block-post-content", 1},
	} {
		q := newPublicationQueue(t)
		q.pageURL = tc.url
		q.send = func(r *http.Request) (*http.Response, error) {
			switch r.URL.String() {
			case tc.url:
				html := `<link rel="canonical" href="` + tc.url + `"><meta property="og:type" content="article"><main><h1>Проверка</h1><div class="` + tc.container + `">` + strings.Repeat(`<p>`+strings.Repeat("Абзац статьи. ", 10)+`</p>`, 2) + `<img src="` + image + `"><img src="https://other.invalid/tracking.png"></div></main>`
				return reply(200, "text/html", html), nil
			case image:
				return reply(200, "image/png", png), nil
			default:
				t.Fatal("посторонний запрос")
				return nil, nil
			}
		}
		q.once(t)
		if q.requests != 1+tc.images || q.published != 1 || q.staged != 1 || !q.incomplete || tc.images == 1 && q.saved != article.ImageHash(image) {
			t.Fatalf("загрузка %s: запросы %d, ошибка %s", tc.url, q.requests, q.failure)
		}
	}
	q := newPublicationQueue(t)
	q.pageURL = reddit
	q.send = func(*http.Request) (*http.Response, error) {
		return reply(200, "text/html", `<title>Reddit</title><main></main><form hidden><input name="js_challenge"></form>`), nil
	}
	q.once(t)
	if q.requests != 1 || q.checkpoints != 0 || q.published != 0 || q.failure != "extract" {
		t.Fatal("проверочная страница не должна становиться копией", q.failure)
	}
	q = newPublicationQueue(t)
	q.pageURL = reddit
	q.work.LocalOnly = true
	q.raw = []byte(`<link rel="canonical" href="` + reddit + `"><main><shreddit-post id="t3_1abcdef" post-title="Проверка"><div slot="text-body" class="md"><p>Пост из браузера.</p></div></shreddit-post></main>`)
	q.once(t)
	if q.requests != 0 || q.published != 1 || q.staged != 1 {
		t.Fatal("локальная обработка поста", q.failure)
	}
}

func TestWorkOnceRejectBeforeGET(t *testing.T) {
	for _, work := range []store.Work{
		{Attempts: 3}, {Attempts: 4, RedirectHops: 1, RedirectURL: original},
		{Attempts: 1, RedirectHops: 1, RedirectURL: "https://habr.com/ru/articles/43/"},
		{Attempts: 1, RedirectHops: 4, RedirectURL: original},
		{RedirectHops: 1, RedirectURL: original},
	} {
		q := newPublicationQueue(t)
		q.work = work
		q.once(t)
		if q.failure != "http" || q.deferred != 0 || q.check != nil {
			t.Fatal("нет отказа до GET")
		}
	}
}

func TestWorkOnceImages(t *testing.T) {
	for _, status := range []int{200, 429} {
		q := newPublicationQueue(t)
		q.work.ImagesOnly = true
		q.cached = article.ImageHash(imageURL)
		q.raw = []byte(illustrated(imageURL, imageURL+"2", imageURL+"2"))
		q.send = func(r *http.Request) (*http.Response, error) {
			if r.URL.String() != imageURL+"2" {
				t.Fatal("лишний GET при дозагрузке")
			}
			return reply(status, "image/png", png), nil
		}
		q.once(t)
		level := "INFO"
		if status == 429 {
			level = "WARN"
		}
		e := q.finishedEvent(t, "images_done", level)
		if e["snapshot_id"] != nil || (e["images_incomplete"] == true) != (status == 429) {
			t.Fatal(e)
		}
		stages := q.events(t, "job.stage")
		if len(stages) < 3 || stages[0]["source"] != "local" || stages[2]["stage"] != "images" || stages[2]["cached"] != 1.0 ||
			(stages[2]["downloaded"] == 1.0) != (status == 200) || (stages[2]["failed"] == 1.0) != (status == 429) ||
			stages[2]["skipped"] != 0.0 || stages[2]["left"] != 0.0 {
			t.Fatal(stages)
		}
		if q.requests != 1 || q.work.Attempts != 0 || !q.finished || q.incomplete != (status != 200) || q.checkpoints+q.staged+q.published != 0 {
			t.Fatal("дозагрузка изменила текст или потеряла итог")
		}
		if status == 200 && q.saved != article.ImageHash(imageURL+"2") || status == 429 && (q.extended != 105_000 || q.saved != "") {
			t.Fatal("неверный результат загрузки изображения")
		}
	}
}

func TestWorkOnceImageReservation(t *testing.T) {
	for _, saveErr := range []error{store.ErrImageChanged, store.ErrConflict, store.ErrLease, io.ErrClosedPipe} {
		q := newPublicationQueue(t)
		q.saveErr = saveErr
		q.raw = []byte(illustrated(imageURL, imageURL+"2"))
		q.send = func(*http.Request) (*http.Response, error) { return reply(200, "image/png", png), nil }
		if saveErr == store.ErrImageChanged {
			q.once(t)
			if e := q.finishedEvent(t, "published", "WARN"); e["snapshot_id"] != 42.0 || e["images_incomplete"] != true {
				t.Fatal(e)
			}
			if q.saved != article.ImageHash(imageURL+"2") || !q.incomplete || q.published != 1 {
				t.Fatal("после подмены нужна следующая картинка и публикация с предупреждением")
			}
			continue
		}
		if taken, err := WorkOnce(q.ctx, q, q.client); !taken || !errors.Is(err, saveErr) || q.requests != 1 || q.staged != 0 {
			t.Fatal("ошибка записи принята за подмену картинки", saveErr, err)
		}
	}
}

func TestWorkOnceErrors(t *testing.T) {
	for _, status := range []int{404, 503} {
		q := newPublicationQueue(t)
		q.transitionErr = store.ErrLease
		q.send = func(*http.Request) (*http.Response, error) { return reply(status, "", ""), nil }
		if taken, err := WorkOnce(q.ctx, q, q.client); !taken || !errors.Is(err, store.ErrLease) {
			t.Fatal("потерян сбой перехода", taken, err)
		}
		if e := q.finishedEvent(t, "lease_lost", "WARN"); e["next_at"] != nil {
			t.Fatal(e)
		}
	}
	q := newPublicationQueue(t)
	q.work.ImagesOnly, q.imageErr = true, io.ErrUnexpectedEOF
	if taken, err := WorkOnce(q.ctx, q, q.client); !taken || !errors.Is(err, q.imageErr) || q.finished || q.failure != "" {
		t.Fatal("потерян сбой чтения HTML", taken, err)
	}
	q = newPublicationQueue(t)
	ctx, cancel := context.WithCancel(q.ctx)
	defer cancel()
	q.send = func(*http.Request) (*http.Response, error) { cancel(); return nil, ctx.Err() }
	if taken, err := WorkOnce(ctx, q, q.client); !taken || !errors.Is(err, context.Canceled) || q.deferred != 0 || q.failure != "" {
		t.Fatal("отмена изменила задание", taken, err)
	}
	q.finishedEvent(t, "interrupted", "INFO")
	if taken, err := WorkOnce(ctx, q, q.client); taken || !errors.Is(err, context.Canceled) || q.claims != 1 {
		t.Fatal("захват после отмены", taken, err)
	}
}

func TestDownloadPublication(t *testing.T) {
	q := newPublicationQueue(t)
	q.raw = []byte(illustrated(imageURL))
	q.send = func(*http.Request) (*http.Response, error) { return reply(404, "", ""), nil }
	if id, err := Download(t.Context(), q, q.work.Publication, q.client); err != nil || id != 42 || !q.incomplete || q.requests != 1 || q.work.Attempts != 0 {
		t.Fatal("повтор с сохранённым HTML", id, err)
	}
	q = newPublicationQueue(t)
	q.send = func(*http.Request) (*http.Response, error) { return reply(503, "", ""), nil }
	if id, err := Download(t.Context(), q, q.work.Publication, q.client); err == nil || id != 0 || q.deferred != 105_000 || q.failure != "" {
		t.Fatal("потерян повтор при явной загрузке", id, err)
	}
	q = newPublicationQueue(t)
	q.client.Policy.MaxAttempts = 1
	q.send = func(*http.Request) (*http.Response, error) { return nil, errors.New("private URL") }
	if id, err := Download(t.Context(), q, q.work.Publication, q.client); err == nil || id != 0 || strings.Contains(err.Error(), "private") || q.failure != "unavailable" {
		t.Fatal("ошибка сайта при явной загрузке", id, err)
	}
}

const genericURL = "https://notes.example/posts/storage?utm_source=rss"
const genericHead = `<link rel="canonical" href="/posts/storage?utm_source=rss">`
const genericBody = `<article><h1>Хранение</h1><div itemprop="articleBody">
<p>Перед началом переноса сохраните отдельно все файлы архива и проверьте, что они открываются без сети.</p>
<p>После восстановления сравните содержимое последнего абзаца каждой статьи с оригиналом. Архив проверен.</p></div></article>`

func TestPublicationCheckError(t *testing.T) {
	const login = `<form><input type="password">PRIVATE</form>`
	for _, tc := range []struct {
		url, raw string
		want     error
	}{
		{original, `<article data-article-id="43">PRIVATE</article>`, source.ErrMismatchedID},
		{original, strings.Replace(page, "Тело публикации", "", 1), source.ErrEmptyBody},
		{genericURL, login, source.ErrUnverifiedID},
		{genericURL, genericHead + `<meta property="og:url" content="/other?x=PRIVATE">` + login, source.ErrMismatchedID},
		{genericURL, genericHead + `<main>Включите JavaScript</main>`, source.ErrNoContent},
		{genericURL, genericHead + login, source.ErrPaywall},
	} {
		t.Run(tc.url+"/"+tc.want.Error(), func(t *testing.T) {
			q := newPublicationQueue(t)
			q.pageURL = tc.url
			q.send = func(*http.Request) (*http.Response, error) { return reply(200, "text/html", tc.raw), nil }
			q.once(t)
			want := store.PageCheck{Message: tc.want.Error(), Unavailable: tc.want == source.ErrPaywall}
			category := "extract"
			if want.Unavailable {
				category = "unavailable"
			}
			if q.failure != category || q.check == nil || *q.check != want || q.checkpoints+q.staged+q.published+q.defers != 0 || q.requests != 1 || q.failures != 1 {
				t.Fatalf("проверка оригинала: %s %+v, ожидалось %s %+v", q.failure, q.check, category, want)
			}
			q = newPublicationQueue(t)
			q.pageURL, q.raw, q.work.LocalOnly = tc.url, []byte(tc.raw), true
			q.once(t)
			if q.failure != "extract" || q.check != nil || q.checkpoints+q.staged+q.published+q.defers != 0 || q.failures != 1 {
				t.Fatal("ошибка локальной копии изменила проверку оригинала")
			}
		})
	}
}

func TestGenericRedirect(t *testing.T) {
	for _, target := range []string{"https://notes.example/posts/storage/?utm_source=rss", "https://notes.example/posts/storage", "https://elsewhere.example/posts/storage?utm_source=rss"} {
		q := newPublicationQueue(t)
		q.pageURL = genericURL
		q.send = func(*http.Request) (*http.Response, error) {
			r := reply(301, "", "")
			r.Header.Set("Location", target)
			return r, nil
		}
		q.once(t)
		if q.requests != 1 || q.failure != "http" || q.check == nil || q.check.Unavailable {
			t.Fatal("неверный переход", target, q.requests, q.check)
		}
		q = newPublicationQueue(t)
		q.pageURL = genericURL
		q.work.Attempts, q.work.RedirectURL, q.work.RedirectHops = 1, target, 1
		q.once(t)
		if q.failure != "http" || q.check != nil {
			t.Fatal("возобновление чужого перехода", target)
		}
	}
	a, err := source.Resolve(genericURL)
	if err != nil {
		t.Fatal(err)
	}
	a.URL = "https://notes.example/posts/storage"
	if _, err := redirect(a, genericURL); !errors.Is(err, httpclient.ErrUnsafe) {
		t.Fatal("подмена исходного URL при совпадении ключа", err)
	}
}
