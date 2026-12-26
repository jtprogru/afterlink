package web

import (
	"encoding/json"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jtprogru/afterlink/internal/store"
)

func TestUISingleJobResult(t *testing.T) {
	s := &Server{}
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
		if got := s.batchSummary(b); got.Result != tc.label || got.Tone != tone || got.State != tc.batch {
			t.Errorf("%s/%s: %+v, нужны %q и %q", tc.batch, tc.job, got, tc.label, tone)
		}
	}
}

func TestUIProcessingPages(t *testing.T) {
	s, db := coreServer(t)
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
	for i := 1; i <= 12; i++ {
		processingAdd(t, db, i)
	}
	if _, err := db.Writer.Exec(`INSERT INTO schedules VALUES (1,1,'UTC',10,0,0,1000,0);
INSERT INTO batches(id,kind,state,created_at) SELECT seq,'timer','done',100 FROM articles WHERE seq<=11;
INSERT INTO jobs(id,article_id,batch_id,operation,state,updated_at,error) SELECT seq,id,1,'process','failed',200,'HTTP 503' FROM articles WHERE seq<=11;
INSERT INTO jobs(article_id,batch_id,operation,state,updated_at) SELECT id,seq,'process','cancelled',200 FROM articles WHERE seq BETWEEN 2 AND 11;
INSERT INTO timer_runs SELECT 1,id,100,'scheduled',id,id,id FROM batches`); err != nil {
		t.Fatal(err)
	}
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
	post("batches", v, 200)
	post("batches", v, 409)
	if b := get("?batch=12"); len(b.Jobs) != 2 || b.Jobs[0].ArticleID != p.Retries[0].ArticleID || b.Jobs[1].ArticleID != last.Retries[0].ArticleID {
		t.Fatal(b)
	}
	v = url.Values{"mode": {"waiting"}, "limit": {"2"}, "expected": {p.Preview.Expected}}
	post("batches", v, 409)
	v.Set("limit", "1")
	post("batches", v, 200)
	post("batches", v, 409)
	post("batches/13/pause", nil, 200)
	post("batches/13/pause", nil, 409)
	post("batches/13/resume", nil, 200)
	post("batches/13/stop", nil, 200)
	post("batches/13/resume", nil, 409)
	if b := get("?batch=13"); len(b.Jobs) != 1 || b.Jobs[0].State != "cancelled" || b.History[0].CanControl {
		t.Fatal(b)
	}
	v = url.Values{"period": {"10"}, "cap": {"9223372036854775807"}, "zone": {"Europe/Berlin"}}
	if p := get("?" + v.Encode()); !p.Checked || p.Plan.NextAt == nil || p.Plan.Cap != v.Get("cap") || p.Schedule != nil {
		t.Fatal(p.Plan)
	}
	post("schedule", v, 200)
	post("schedule", v, 409)
	post("schedule/disable", url.Values{"schedule_id": {"1"}}, 409)
	active := get("").Schedule
	if active == nil || active.ID != "2" || active.Zone != v.Get("zone") || active.Cap != v.Get("cap") {
		t.Fatal(active)
	}
	post("schedule/disable", url.Values{"schedule_id": {active.ID}}, 200)
	if _, err := db.Writer.Exec(`UPDATE jobs SET state='cancelled' WHERE id=1`); err != nil {
		t.Fatal(err)
	}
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
	s, db := coreServer(t)
	cookie := coreResponse(t, s, coreRequest("GET", "/api/ui/v1/bootstrap", nil), 200).Result().Cookies()[0]
	processingAdd(t, db, 1)
	if _, err := db.Writer.Exec(`WITH RECURSIVE seq(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM seq WHERE n<5000)
 INSERT INTO batches(id,kind,state,created_at) SELECT n,'single','done',100 FROM seq;
 INSERT INTO jobs(article_id,batch_id,operation,state,updated_at) SELECT a.id,b.id,'process','succeeded',1000 FROM articles a,batches b`); err != nil {
		t.Fatal(err)
	}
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
