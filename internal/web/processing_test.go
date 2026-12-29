package web

import (
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jtprogru/afterlink/internal/store"
)

func processingGet(t *testing.T, s *Server, cookie *http.Cookie, path, tag string, status int) *httptest.ResponseRecorder {
	t.Helper()
	r := coreRequest("GET", path, nil)
	r.AddCookie(cookie)
	r.Header.Set("If-None-Match", tag)
	return coreResponse(t, s, r, status)
}

func processingPost(t *testing.T, s *Server, cookie *http.Cookie, csrf, path string, v url.Values, status int) {
	t.Helper()
	v.Set("csrf", csrf)
	r := coreRequest("POST", "/processing/"+path, strings.NewReader(v.Encode()))
	r.AddCookie(cookie)
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	coreResponse(t, s, r, status)
}

func TestWorkerHint(t *testing.T) {
	s, db := processingServer(t)
	addr := catalogAddress(t, 42)
	db.card = store.ArticleCard{ID: addr.ArticleID(), Address: addr, Seq: 1, Busy: true, Latest: store.CardJob{ID: 1, Operation: "process", State: "queued"}}
	if page := coreResponse(t, s, coreRequest("GET", "/", nil), 200).Body.String(); !strings.Contains(page, `href="/processing"`) {
		t.Error("на главной нет перехода к обработке")
	}
	for _, path := range []string{"/processing", "/articles/" + string(db.card.ID)} {
		page := coreResponse(t, s, coreRequest("GET", path, nil), 200).Body.String()
		if !strings.Contains(page, "<code>make docker-worker-up</code>") || !strings.Contains(page, "<code>make docker-work-once</code>") {
			t.Errorf("%s: нет подсказки про отдельный обработчик", path)
		}
	}
}

func TestLivePageHints(t *testing.T) {
	s, db := processingServer(t)
	s.direct, s.installed = nil, false // Как в NewLiveScenario.
	addr := catalogAddress(t, 42)
	db.card = store.ArticleCard{ID: addr.ArticleID(), Address: addr, Seq: 1, Busy: true}
	for path, want := range map[string]string{
		"/":                               `id="label-total">В каталоге</span>`,
		"/catalog":                        `id="missing-link"`,
		"/articles/" + string(db.card.ID): "без обработчика",
		"/processing":                     "<code>afterlink schedule-once</code>",
		"/search":                         "Проиндексировано документов: 0",
	} {
		body := coreResponse(t, s, coreRequest("GET", path, nil), 200).Body.String()
		if !strings.Contains(body, want) || strings.Contains(body, "/static/live.js") != (path != "/search") {
			t.Errorf("%s: проверьте автообновление и подсказку %q", path, want)
		}
		for _, hidden := range []string{"--data-dir", "Последний сигнал", "Нет сигнала", "make docker-"} {
			if strings.Contains(body, hidden) {
				t.Errorf("%s: показано %q", path, hidden)
			}
		}
	}
}

func TestProcessingSignedBatch(t *testing.T) {
	s, db := processingServer(t)
	cookie, csrf, _ := coreSession(t, s)
	other, otherCSRF, _ := coreSession(t, s)
	s.client.Policy.MinDelay = 8 * time.Second
	s.client.Policy.MaxDelay = 10 * time.Second
	db.page.Preview = store.BatchPreview{Count: 3, Requests: 3, Fingerprint: processingDigest}
	for _, q := range []string{"limit=0", "limit=%2B1", "limit=１", "limit=9223372036854775808", "limit=2&limit=2", "period=525601&zone=UTC&cap=1", "period=1&zone=Local&cap=1", "period=1&zone=../UTC&cap=1", "period=1&zone=UTC&cap=-1"} {
		processingGet(t, s, cookie, "/processing?"+q, "", 422)
	}
	w := processingGet(t, s, cookie, "/processing", "", 200)
	if !strings.Contains(w.Body.String(), "16–20 с") || !strings.Contains(w.Body.String(), "В партию войдут: 3") {
		t.Fatal("wrong preview")
	}
	expected := regexp.MustCompile(`name="expected" value="([^"]+)"`).FindStringSubmatch(w.Body.String())
	if len(expected) != 2 {
		t.Fatal("missing signature")
	}
	v := url.Values{"mode": {"waiting"}, "limit": {"3"}}
	db.limit = 3
	processingPost(t, s, cookie, csrf, "batches", v, 409)
	v.Set("expected", expected[1])
	processingPost(t, s, other, otherCSRF, "batches", v, 409)
	db.limit = 2
	v.Set("limit", "2")
	processingPost(t, s, cookie, csrf, "batches", v, 409)
	v.Set("limit", "3")
	// Четвёртое поступление не меняет подписанные параметры первых трёх.
	db.limit = 0
	db.page.Preview = store.BatchPreview{Count: 4, Requests: 4, Fingerprint: strings.Repeat("a", 64)}
	if current := processingGet(t, s, cookie, "/processing", "", 200).Body.String(); !strings.Contains(current, "В партию войдут: 4") || strings.Contains(current, expected[1]) {
		t.Fatal("расчёт не изменился при новом поступлении")
	}
	db.expect(processingWrite{start: 3}, 1, nil)
	processingPost(t, s, cookie, csrf, "batches", v, 303)
	db.limit = 3
	db.page.Preview = store.BatchPreview{Count: 1, Requests: 1, Fingerprint: strings.Repeat("b", 64)}
	db.expect(processingWrite{start: 3}, 0, store.ErrConflict)
	processingPost(t, s, cookie, csrf, "batches", v, 409)
	for _, action := range []string{"pause", "resume", "stop"} {
		db.expect(processingWrite{batch: 1, action: action}, 0, nil)
		processingPost(t, s, cookie, csrf, "batches/1/"+action, url.Values{}, 303)
	}
	db.limit = 0
	b := store.Batch{ID: 1, Kind: "manual", State: "stopped", Cancelled: 3}
	for i := int64(1); i <= 3; i++ {
		b.Jobs = append(b.Jobs, store.BatchJob{ID: i, BatchArticle: processingArticle(i), State: "cancelled", Operation: "process"})
	}
	db.page.History = []store.Batch{b}
	db.page.Counts = map[string]int{"cancelled": 3}
	page := processingGet(t, s, cookie, "/processing", "", 200).Body.String()
	if strings.Count(page, `id="job-`) != 3 || !strings.Contains(page, `id="batch-1"`) || !strings.Contains(page, "Отменено: 3</span>") {
		t.Fatal("не показан итог остановленной партии")
	}
}

func TestProcessingActivityETagAndRetry(t *testing.T) {
	s, db := processingServer(t)
	cookie, csrf, _ := coreSession(t, s)
	a := processingArticle(1)
	id := a.ArticleID
	db.page = store.Processing{
		Counts:  map[string]int{"queued": 1},
		History: []store.Batch{{ID: 1, Kind: "single", State: "active", Jobs: []store.BatchJob{{ID: 1, BatchArticle: a, State: "queued", Operation: "process"}}}},
	}
	w := processingGet(t, s, cookie, "/processing", "", 200)
	if !strings.Contains(w.Body.String(), "Ограничений HTTP нет") {
		t.Fatal("неясно, есть ли пауза сайта")
	}
	tag := w.Header().Get("ETag")
	if tag == "" || !strings.Contains(w.Body.String(), "Статья №1") || processingGet(t, s, cookie, "/processing", tag, 304).Body.Len() != 0 {
		t.Fatal("ETag")
	}
	db.now = 103900
	job := &db.page.History[0].Jobs[0]
	job.State, job.NextAt, job.Error = "retry_wait", 160000, "HTTP 503"
	db.page.Counts = map[string]int{"retry_wait": 1}
	db.page.NextRetry = &job.NextAt
	db.page.Limits = []store.ProcessingLimit{
		{Key: "x.example", Reason: "spacing", Until: 104000, Remaining: 1},
		{Key: "y.example", Reason: "rate_limit", Until: 143000, Remaining: 40},
	}
	db.page.RateLimited = []string{"y.example"}
	w = processingGet(t, s, cookie, "/processing", tag, 200)
	tag = w.Header().Get("ETag")
	for _, text := range []string{"ещё 1 с", "интервал между запросами", "HTTP 429: сайт ограничил запросы", "00:01:44 UTC", "00:02:23 UTC", "00:02:40 UTC", "HTTP 503"} {
		if !strings.Contains(w.Body.String(), text) {
			t.Error(text)
		}
	}
	processingGet(t, s, cookie, "/processing", tag, 304)
	db.now = 104000
	db.page.Limits = db.page.Limits[1:]
	db.page.Limits[0].Remaining = 39
	w = processingGet(t, s, cookie, "/processing", tag, 200)
	if strings.Contains(w.Body.String(), "x.example") || !strings.Contains(w.Body.String(), "y.example") {
		t.Fatal("spacing expiry")
	}
	job.State, job.Title = "failed", "<HTML>"
	db.page.History[0].State, db.page.History[0].Failed = "done", 1
	db.page.Counts, db.page.NextRetry = map[string]int{"failed": 1}, nil
	a.FailedJobID, a.Title = 1, job.Title
	db.page.Preview = store.BatchPreview{Failed: 1, Retries: []store.BatchArticle{a}}
	w = processingGet(t, s, cookie, "/processing", "", 200)
	if strings.Contains(w.Body.String(), "интервал между запросами") || !strings.Contains(w.Body.String(), "y.example") || !strings.Contains(w.Body.String(), "&lt;HTML&gt;") {
		t.Fatal("empty queue")
	}
	db.now = 143000
	db.page.Limits, db.page.RateLimited = nil, nil
	w = processingGet(t, s, cookie, "/processing", w.Header().Get("ETag"), 200)
	if strings.Contains(w.Body.String(), "y.example") || strings.Contains(w.Body.String(), "Ограничений HTTP нет") {
		t.Fatal("429 expiry")
	}
	v := url.Values{"mode": {"retry"}}
	processingPost(t, s, cookie, csrf, "batches", v, 422)
	v.Add("retry", string(id)+":2")
	db.expect(processingWrite{retry: processingRetries{id: 2}}, 0, store.ErrConflict)
	processingPost(t, s, cookie, csrf, "batches", v, 409)
	v.Set("retry", string(id)+":1")
	v.Add("retry", string(id)+":1")
	processingPost(t, s, cookie, csrf, "batches", v, 422)
	v.Set("retry", string(id)+":1")
	db.expect(processingWrite{retry: processingRetries{id: 1}}, 2, nil)
	processingPost(t, s, cookie, csrf, "batches", v, 303)
}

func TestProcessingSchedule(t *testing.T) {
	s, db := processingServer(t)
	cookie, csrf, _ := coreSession(t, s)
	plan := store.Schedule{Period: 1, Zone: "Europe/Moscow", Cap: math.MaxInt64}
	v := url.Values{"period": {"1"}, "zone": {"Europe/Moscow"}, "cap": {"9223372036854775807"}}
	w := processingGet(t, s, cookie, "/processing?"+v.Encode(), "", 200)
	if !strings.Contains(w.Body.String(), "Сейчас попадут: 0") || !strings.Contains(w.Body.String(), "01.01.1970 03:02:40") {
		t.Fatal("no preview")
	}
	db.expect(processingWrite{enable: plan}, 0, nil)
	processingPost(t, s, cookie, csrf, "schedule", v, 303)
	db.expect(processingWrite{enable: plan}, 0, store.ErrConflict)
	processingPost(t, s, cookie, csrf, "schedule", v, 409)
	db.now = 160000
	active := plan
	active.ID, active.NextAt = 1, 220000
	db.page.Schedule = &active
	job := store.BatchJob{ID: 1, BatchArticle: processingArticle(1), Operation: "process", State: "queued"}
	db.page.Counts = map[string]int{"queued": 1}
	db.page.History = []store.Batch{{ID: 1, Kind: "timer", State: "active", Jobs: []store.BatchJob{job}}}
	db.page.Runs = []store.TimerRun{{ScheduledAt: 160000, RunAt: 160000, Reason: "scheduled", FirstSeq: 1, LastSeq: 1, Batch: &db.page.History[0]}}
	disableForm := func() url.Values {
		t.Helper()
		page := processingGet(t, s, cookie, "/processing", "", 200)
		match := regexp.MustCompile(`name="schedule_id" value="([0-9]+)"`).FindStringSubmatch(page.Body.String())
		if match == nil {
			t.Fatal("в форме выключения нет ID расписания")
		}
		return url.Values{"schedule_id": {match[1]}}
	}
	for _, invalid := range []url.Values{{}, {"schedule_id": {"0"}}, {"schedule_id": {"abc"}}, {"schedule_id": {"1", "1"}}} {
		processingPost(t, s, cookie, csrf, "schedule/disable", invalid, 422)
	}
	old := disableForm()
	db.expect(processingWrite{disable: 1}, 0, nil)
	processingPost(t, s, cookie, csrf, "schedule/disable", old, 303)
	db.page.Schedule = nil
	w = processingGet(t, s, cookie, "/processing", "", 200)
	for _, text := range []string{"Расписание выключено", "Поступления: 1–1", `href="#batch-1"`, `id="job-1"`} {
		if !strings.Contains(w.Body.String(), text) {
			t.Error(text)
		}
	}
	db.expect(processingWrite{enable: plan}, 0, nil)
	processingPost(t, s, cookie, csrf, "schedule", v, 303)
	active.ID = 2
	db.page.Schedule = &active
	current := disableForm()
	db.expect(processingWrite{disable: 1}, 0, store.ErrConflict)
	processingPost(t, s, cookie, csrf, "schedule/disable", old, 409)
	db.expect(processingWrite{disable: 2}, 0, nil)
	processingPost(t, s, cookie, csrf, "schedule/disable", current, 303)
}

func TestProcessingLongHistory(t *testing.T) {
	s, db := processingServer(t)
	cookie, _, _ := coreSession(t, s)
	db.page = singleJobHistory(1000)
	start := time.Now()
	w := processingGet(t, s, cookie, "/processing", "", 200)
	t.Logf("1000 single jobs: %d bytes in %s", w.Body.Len(), time.Since(start))
	if strings.Count(w.Body.String(), `id="job-`) != 1000 {
		t.Fatal("incomplete history")
	}
}
