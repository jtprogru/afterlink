package web

import (
	"encoding/json"
	"math"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jtprogru/afterlink/internal/store"
)

func TestUISingleJobResult(t *testing.T) {
	for _, tc := range []struct{ batch, job, label string }{
		{"active", "queued", "В очереди"}, {"active", "running", "В работе"},
		{"active", "retry_wait", "Ждёт повтора"}, {"done", "failed", "Ошибка"},
		{"done", "succeeded", "Выполнено"}, {"done", "cancelled", "Отменено"},
		{"paused", "queued", "На паузе"}, {"stopped", "cancelled", "Остановлена пользователем"},
	} {
		b := store.Batch{Kind: "single", State: tc.batch, Jobs: []store.BatchJob{{State: tc.job}}}
		tone := tc.job
		if tc.batch == "paused" || tc.batch == "stopped" {
			tone = tc.batch
		}
		if got := batchSummary(b); got.Result != tc.label || got.Tone != tone || got.State != tc.batch || got.CanControl != (tc.batch == "paused") {
			t.Errorf("%s/%s: %+v, нужны %q и %q", tc.batch, tc.job, got, tc.label, tone)
		}
	}
}

func processingPages() store.Processing {
	p := store.Processing{
		Counts:  map[string]int{"failed": 11, "cancelled": 10},
		Preview: store.BatchPreview{Count: 1, Requests: 1, Fingerprint: processingDigest, Failed: 11},
	}
	failed := store.Batch{ID: 1, Kind: "timer", State: "done", Failed: 11, CreatedAt: 100}
	for i := int64(1); i <= 11; i++ {
		a := processingArticle(i)
		failed.Jobs = append(failed.Jobs, store.BatchJob{ID: i, BatchArticle: a, Operation: "process", State: "failed", UpdatedAt: 200, Error: "HTTP 503"})
		a.FailedJobID = i
		p.Preview.Retries = append(p.Preview.Retries, a)
	}
	for i := int64(11); i >= 2; i-- {
		job := store.BatchJob{ID: i + 10, BatchArticle: processingArticle(i), Operation: "process", State: "cancelled", UpdatedAt: 200}
		p.History = append(p.History, store.Batch{ID: i, Kind: "timer", State: "done", Cancelled: 1, CreatedAt: 100, Jobs: []store.BatchJob{job}})
	}
	p.History = append(p.History, failed)
	for i := range p.History {
		b := &p.History[i]
		p.Runs = append(p.Runs, store.TimerRun{ScheduledAt: b.ID, RunAt: 100, Reason: "scheduled", FirstSeq: b.ID, LastSeq: b.ID, Batch: b})
	}
	return p
}

func TestUIProcessingPages(t *testing.T) {
	s, db := processingServer(t)
	w := coreResponse(t, s, coreRequest("GET", "/api/ui/v1/bootstrap", nil), 200)
	cookie := w.Result().Cookies()[0]
	var session struct{ CSRF string }
	if err := json.Unmarshal(w.Body.Bytes(), &session); err != nil {
		t.Fatal(err)
	}
	const path = "/api/ui/v1/processing"
	get := func(query string) uiProcessingData {
		t.Helper()
		w := processingGet(t, s, cookie, path+query, "", 200)
		var page struct {
			Screen string
			Data   uiProcessingData
		}
		if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil || page.Screen != "processing" {
			t.Fatal(err, w.Body.String())
		}
		return page.Data
	}
	if p := get(""); p.History == nil || p.Jobs == nil || p.Retries == nil || p.Runs == nil || p.Limits == nil || p.Running == nil {
		t.Fatal("пустые списки должны быть массивами")
	}
	db.page = processingPages()
	p := get("?size=10")
	if len(p.History) != 10 || p.History[0].ID != "11" || len(p.Jobs) != 0 || !p.Paging.HasNext || len(p.Runs) != 10 || len(p.Retries) != 10 || p.Counts["failed"] != 11 || p.Preview.Count != 1 {
		t.Fatal(p)
	}
	filtered := get("?size=10&status=failed&job=11")
	if len(filtered.History) != 1 || filtered.BatchID != "1" || filtered.JobPaging.Page != 2 || filtered.Counts["cancelled"] != 10 || len(filtered.Runs) != 10 {
		t.Fatal(filtered)
	}
	if empty := get("?status=running"); len(empty.History) != 0 || empty.Counts["failed"] != 11 {
		t.Fatal(empty)
	}
	last := get("?size=10&job=11&retries=2&runs=999")
	if last.Paging.Page != 2 || last.JobPaging.Page != 2 || len(last.History) != 1 || last.History[0].Total != 11 || last.History[0].Failed != 11 || len(last.Jobs) != 1 || last.Jobs[0].ID != "11" || last.Jobs[0].Error != "HTTP 503" || last.Preview != p.Preview {
		t.Fatal(last)
	}
	if len(last.Retries) != 1 || last.Retries[0].FailedJobID != "11" || len(last.Runs) != 1 || last.Runs[0].Batch == nil || last.Runs[0].Batch.Failed != 11 {
		t.Fatal(last)
	}
	if b := get("?size=10&batch=1&jobs=1"); b.Paging.Page != 2 || len(b.Jobs) != 10 || b.Jobs[0].ID != "1" || !b.JobPaging.HasNext {
		t.Fatal(b)
	}
	for _, q := range []string{"?status=done", "?status=failed&status=queued", "?batch=0", "?batch=1&batch=2", "?job=-1", "?batch=1&job=2", "?page=0", "?size=1", "?runs=-2", "?jobs=abc", "?retries=0"} {
		processingGet(t, s, cookie, path+q, "", 422)
	}
	processingGet(t, s, cookie, path+"?batch=999", "", 404)
	processingGet(t, s, cookie, path+"?status=failed&batch=999", "", 404)
	processingGet(t, s, cookie, path+"?status=failed&job=999", "", 404)
	if !apiOnly {
		processingGet(t, s, cookie, "/processing?page=1", "", 422)
	}
	post := func(command string, values url.Values, status int) {
		t.Helper()
		r := coreRequest("POST", path+"/"+command, strings.NewReader(values.Encode()))
		r.AddCookie(cookie)
		r.Header.Set("Origin", "http://"+coreHost)
		r.Header.Set("Sec-Fetch-Site", "same-origin")
		r.Header.Set("X-CSRF-Token", session.CSRF)
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		coreResponse(t, s, r, status)
	}
	v := url.Values{"mode": {"retry"}, "retry": {p.Retries[0].ArticleID + ":1", last.Retries[0].ArticleID + ":11"}, "extra": {"1"}}
	post("batches", v, 422)
	delete(v, "extra")
	first, lastArticle := processingArticle(1), processingArticle(11)
	retry := processingWrite{retry: processingRetries{first.ArticleID: 1, lastArticle.ArticleID: 11}}
	db.expect(retry, 12, nil)
	post("batches", v, 200)
	db.expect(retry, 0, store.ErrConflict)
	post("batches", v, 409)
	retried := store.Batch{ID: 12, Kind: "retry", State: "active", Jobs: []store.BatchJob{
		{ID: 22, BatchArticle: first, Operation: "process", State: "queued"},
		{ID: 23, BatchArticle: lastArticle, Operation: "process", State: "queued"},
	}}
	db.page.History = append([]store.Batch{retried}, db.page.History...)
	db.page.Counts["queued"] = 2
	if b := get("?batch=12"); len(b.Jobs) != 2 || b.Jobs[0].ArticleID != p.Retries[0].ArticleID || b.Jobs[1].ArticleID != last.Retries[0].ArticleID {
		t.Fatal(b)
	}
	v = url.Values{"mode": {"waiting"}, "limit": {"2"}, "expected": {p.Preview.Expected}}
	db.limit = 2
	post("batches", v, 409)
	v.Set("limit", "1")
	db.expect(processingWrite{start: 1}, 13, nil)
	post("batches", v, 200)
	db.limit = 1
	db.page.Preview = store.BatchPreview{}
	db.expect(processingWrite{start: 1}, 0, store.ErrConflict)
	post("batches", v, 409)
	db.limit = 0
	for _, tc := range []struct {
		action string
		err    error
		status int
	}{
		{"pause", nil, 200}, {"pause", store.ErrConflict, 409}, {"resume", nil, 200},
		{"stop", nil, 200}, {"resume", store.ErrConflict, 409},
	} {
		db.expect(processingWrite{batch: 13, action: tc.action}, 0, tc.err)
		post("batches/13/"+tc.action, nil, tc.status)
	}
	stopped := store.Batch{ID: 13, Kind: "manual", State: "stopped", Cancelled: 1, Jobs: []store.BatchJob{
		{ID: 24, BatchArticle: processingArticle(12), Operation: "process", State: "cancelled"},
	}}
	db.page.History = append([]store.Batch{stopped}, db.page.History...)
	db.page.Counts["cancelled"] = 11
	if b := get("?batch=13"); len(b.Jobs) != 1 || b.Jobs[0].State != "cancelled" || b.History[0].CanControl {
		t.Fatal(b)
	}
	v = url.Values{"period": {"10"}, "cap": {"9223372036854775807"}, "zone": {"Europe/Berlin"}}
	if p := get("?" + v.Encode()); !p.Checked || p.Plan.NextAt == nil || *p.Plan.NextAt != 700000 || p.Plan.Cap != v.Get("cap") || p.Schedule != nil {
		t.Fatal(p.Plan)
	}
	plan := store.Schedule{Period: 10, Zone: "Europe/Berlin", Cap: math.MaxInt64}
	db.expect(processingWrite{enable: plan}, 0, nil)
	post("schedule", v, 200)
	db.expect(processingWrite{enable: plan}, 0, store.ErrConflict)
	post("schedule", v, 409)
	db.expect(processingWrite{disable: 1}, 0, store.ErrConflict)
	post("schedule/disable", url.Values{"schedule_id": {"1"}}, 409)
	plan.ID, plan.NextAt = 2, 700000
	db.page.Schedule = &plan
	active := get("").Schedule
	if active == nil || active.ID != "2" || active.Zone != v.Get("zone") || active.Cap != v.Get("cap") {
		t.Fatal(active)
	}
	db.expect(processingWrite{disable: 2}, 0, nil)
	post("schedule/disable", url.Values{"schedule_id": {active.ID}}, 200)
	db.page.Schedule = nil
	batch := &db.page.History[len(db.page.History)-1]
	batch.Jobs[0].State, batch.Cancelled, batch.Failed = "cancelled", 1, 10
	db.page.Counts["cancelled"], db.page.Counts["failed"] = 12, 10
	db.page.Runs[len(db.page.Runs)-1].Batch = batch
	mixed := get("?status=failed&size=10&job=11")
	if len(mixed.Jobs) != 10 || mixed.Jobs[0].ID != "2" || mixed.JobPaging.Page != 1 || mixed.History[0].Total != 11 || mixed.History[0].Cancelled != 1 {
		t.Fatal(mixed)
	}
	if changed := get("?status=failed&job=1"); changed.BatchID != "" || len(changed.History) != 1 {
		t.Fatal(changed)
	}
	if changed := get("?status=failed&batch=13"); changed.BatchID != "" || len(changed.History) != 1 {
		t.Fatal(changed)
	}
}

func TestUIProcessingLongHistory(t *testing.T) {
	s, db := processingServer(t)
	cookie := coreResponse(t, s, coreRequest("GET", "/api/ui/v1/bootstrap", nil), 200).Result().Cookies()[0]
	db.page = singleJobHistory(5000)
	const path = "/api/ui/v1/processing?batch=1"
	start := time.Now()
	w := processingGet(t, s, cookie, path, "", 200)
	t.Logf("%s: 5000 запусков, %d байт за %s", path, w.Body.Len(), time.Since(start))
	for _, want := range []string{`"Page":200`, `"Total":5000`, `"succeeded":5000`} {
		if !strings.Contains(w.Body.String(), want) {
			t.Errorf("нет %s", want)
		}
	}
	if w.Body.Len() > 100000 {
		t.Error("в ответе лишние данные")
	}
	if tag := w.Header().Get("ETag"); tag == "" || processingGet(t, s, cookie, path, tag, 304).Body.Len() != 0 {
		t.Error("неизменившаяся страница повторно передана")
	}
}
