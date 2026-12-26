package web

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jtprogru/afterlink/internal/source"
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

func processingAdd(t *testing.T, db *store.Store, key int) source.ArticleID {
	t.Helper()
	a, err := source.Resolve(fmt.Sprintf("https://habr.com/ru/articles/%d/", key))
	if err != nil {
		t.Fatal(err)
	}
	id, _, err := db.AddArticle(t.Context(), a, 1)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestWorkerHint(t *testing.T) {
	s, db := coreServer(t)
	check := func(path string) {
		t.Helper()
		page := coreResponse(t, s, coreRequest("GET", path, nil), 200).Body.String()
		if !strings.Contains(page, "<code>worker</code>") {
			t.Errorf("%s: нет подсказки про отдельный обработчик", path)
		}
	}
	check("/")
	check("/processing")
	check("/articles/" + string(processingAdd(t, db, 42)))
}

func TestProcessingSignedBatch(t *testing.T) {
	s, db := coreServer(t)
	cookie, csrf, _ := coreSession(t, s)
	other, otherCSRF, _ := coreSession(t, s)
	s.client.Policy.MinDelay = 8 * time.Second
	s.client.Policy.MaxDelay = 10 * time.Second
	for i := 1; i <= 3; i++ {
		processingAdd(t, db, i)
	}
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
	processingPost(t, s, cookie, csrf, "batches", v, 409)
	v.Set("expected", expected[1])
	processingPost(t, s, other, otherCSRF, "batches", v, 409)
	v.Set("limit", "2")
	processingPost(t, s, cookie, csrf, "batches", v, 409)
	v.Set("limit", "3")
	processingAdd(t, db, 4)
	processingPost(t, s, cookie, csrf, "batches", v, 303)
	processingPost(t, s, cookie, csrf, "batches", v, 409)
	for _, action := range []string{"pause", "resume", "stop"} {
		processingPost(t, s, cookie, csrf, "batches/1/"+action, url.Values{}, 303)
	}
	page, err := db.Processing(t.Context(), 0, 1)
	if err != nil || len(page.History) != 1 || page.History[0].Cancelled != 3 {
		t.Fatal(page, err)
	}
}

func TestProcessingActivityETagAndRetry(t *testing.T) {
	s, db := coreServer(t)
	cookie, csrf, _ := coreSession(t, s)
	now := int64(100000)
	s.now = func() time.Time { return time.UnixMilli(now) }
	id := processingAdd(t, db, 24)
	if _, err := db.Enqueue(t.Context(), id, "process", 0, 0, 1); err != nil {
		t.Fatal(err)
	}
	w := processingGet(t, s, cookie, "/processing", "", 200)
	if !strings.Contains(w.Body.String(), "Ограничений HTTP нет") {
		t.Fatal("неясно, есть ли пауза сайта")
	}
	tag := w.Header().Get("ETag")
	if tag == "" || !strings.Contains(w.Body.String(), "Статья №1") || processingGet(t, s, cookie, "/processing", tag, 304).Body.Len() != 0 {
		t.Fatal("ETag")
	}
	if _, err := db.Writer.Exec(`UPDATE jobs SET state='retry_wait',next_at=160000,error='HTTP 503';INSERT INTO http_limits VALUES ('x.example',104000,'spacing'),('y.example',143000,'rate_limit');INSERT INTO worker_status VALUES(1,70000)`); err != nil {
		t.Fatal(err)
	}
	now = 103900
	w = processingGet(t, s, cookie, "/processing", tag, 200)
	tag = w.Header().Get("ETag")
	for _, text := range []string{"ещё 1 с", "интервал между запросами", "HTTP 429: сайт ограничил запросы", "00:01:44 UTC", "00:02:23 UTC", "00:02:40 UTC", "HTTP 503"} {
		if !strings.Contains(w.Body.String(), text) {
			t.Error(text)
		}
	}
	processingGet(t, s, cookie, "/processing", tag, 304)
	now = 104000
	w = processingGet(t, s, cookie, "/processing", tag, 200)
	if strings.Contains(w.Body.String(), "x.example") || !strings.Contains(w.Body.String(), "y.example") {
		t.Fatal("spacing expiry")
	}
	if _, err := db.Writer.Exec(`UPDATE jobs SET state='failed';UPDATE batches SET state='done';UPDATE articles SET title='<HTML>';INSERT INTO http_limits VALUES ('z.example',200000,'spacing')`); err != nil {
		t.Fatal(err)
	}
	w = processingGet(t, s, cookie, "/processing", "", 200)
	if strings.Contains(w.Body.String(), "z.example") || !strings.Contains(w.Body.String(), "y.example") || !strings.Contains(w.Body.String(), "&lt;HTML&gt;") {
		t.Fatal("empty queue")
	}
	now = 143000
	w = processingGet(t, s, cookie, "/processing", w.Header().Get("ETag"), 200)
	if strings.Contains(w.Body.String(), "y.example") || strings.Contains(w.Body.String(), "Ограничений HTTP нет") {
		t.Fatal("429 expiry")
	}
	v := url.Values{"mode": {"retry"}}
	processingPost(t, s, cookie, csrf, "batches", v, 422)
	v.Add("retry", string(id)+":2")
	processingPost(t, s, cookie, csrf, "batches", v, 409)
	v.Set("retry", string(id)+":1")
	v.Add("retry", string(id)+":1")
	processingPost(t, s, cookie, csrf, "batches", v, 422)
	v.Set("retry", string(id)+":1")
	processingPost(t, s, cookie, csrf, "batches", v, 303)
}

func TestProcessingSchedule(t *testing.T) {
	s, db := coreServer(t)
	cookie, csrf, _ := coreSession(t, s)
	s.now = func() time.Time { return time.UnixMilli(100000) }
	v := url.Values{"period": {"1"}, "zone": {"Europe/Moscow"}, "cap": {"9223372036854775807"}}
	w := processingGet(t, s, cookie, "/processing?"+v.Encode(), "", 200)
	if !strings.Contains(w.Body.String(), "Сейчас попадут: 0") {
		t.Fatal("no preview")
	}
	if reason, err := db.Tick(t.Context(), 160000); err != nil || reason != "disabled" {
		t.Fatal(reason, err)
	}
	processingPost(t, s, cookie, csrf, "schedule", v, 303)
	processingPost(t, s, cookie, csrf, "schedule", v, 409)
	processingAdd(t, db, 23)
	if reason, err := db.Tick(t.Context(), 160000); err != nil || reason != "scheduled" {
		t.Fatal(reason, err)
	}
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
	processingPost(t, s, cookie, csrf, "schedule/disable", old, 303)
	w = processingGet(t, s, cookie, "/processing", "", 200)
	for _, text := range []string{"Расписание выключено", "Поступления: 1–1", `href="#batch-1"`, `id="job-1"`} {
		if !strings.Contains(w.Body.String(), text) {
			t.Error(text)
		}
	}
	processingPost(t, s, cookie, csrf, "schedule", v, 303)
	current := disableForm()
	processingPost(t, s, cookie, csrf, "schedule/disable", old, 409)
	processingPost(t, s, cookie, csrf, "schedule/disable", current, 303)
}

func TestProcessingLongHistory(t *testing.T) {
	s, db := coreServer(t)
	cookie, _, _ := coreSession(t, s)
	processingAdd(t, db, 1)
	if _, err := db.Writer.Exec(`WITH RECURSIVE seq(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM seq WHERE n<1000)
 INSERT INTO batches(id,kind,state,created_at) SELECT n,'single','done',0 FROM seq;
 INSERT INTO jobs(article_id,batch_id,operation,state,updated_at) SELECT a.id,b.id,'process','succeeded',1000 FROM articles a,batches b`); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	w := processingGet(t, s, cookie, "/processing", "", 200)
	t.Logf("1000 single jobs: %d bytes in %s", w.Body.Len(), time.Since(start))
	if strings.Count(w.Body.String(), `id="job-`) != 1000 {
		t.Fatal("incomplete history")
	}
}
