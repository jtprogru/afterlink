//go:build slice

package postgres

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jtprogru/afterlink/internal/httpclient"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
	"github.com/jtprogru/afterlink/internal/worker"
)

func TestMissingCopy(t *testing.T) {
	ctx := t.Context()
	conn := connectSlice(t, ctx)
	bucket := sliceBucket(t, "afterlink-slice")
	if err := Init(ctx, conn, bucket); err != nil {
		t.Fatal(err)
	}
	l, err := Open(ctx, conn, bucket)
	if err != nil {
		t.Fatal(err)
	}
	now := time.UnixMilli(fixtureTime)
	work := func(status int) {
		t.Helper()
		now = now.Add(time.Minute)
		policy := httpclient.DefaultPolicy()
		policy.MaxAttempts = 2
		client := &httpclient.Client{Now: func() time.Time { return now }, Policy: policy, Transport: sliceTransport(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
		})}
		if ok, err := worker.WorkOnce(ctx, l, client); err != nil || !ok {
			t.Fatalf("HTTP %d: захват=%t, ошибка=%v", status, ok, err)
		}
	}
	check := func(id source.ArticleID, missing bool) store.ArticleCard {
		t.Helper()
		c, err := l.Card(ctx, id)
		if err != nil || c.MissingCopy != missing || c.Seq == 0 {
			t.Fatalf("карточка seq=%d: missing=%t, ожидалось %t: %v", c.Seq, c.MissingCopy, missing, err)
		}
		catalog, err := l.Library(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range catalog.Articles {
			if r.ID == id {
				if r.MissingCopy != missing || r.Seq != c.Seq || r.Status != c.Status || missing && (r.Active != "" || !r.Unavailable || !r.HasError || r.Status != "waiting" || c.RetryID == 0) {
					t.Fatal("расхождение с каталогом", r, c)
				}
				return c
			}
		}
		t.Fatal("статья исчезла из каталога", id)
		return c
	}
	queue := func(id source.ArticleID, retry int64) {
		t.Helper()
		mode := "process"
		if retry != 0 {
			mode = "retry"
		}
		if _, err := l.QueueArticle(ctx, id, mode, retry, 0); err != nil {
			t.Fatal(err)
		}
	}
	first := queueArticle(t, ctx, l, "99501").ArticleID()
	queue(first, 0)
	work(404)
	refusal := check(first, true)
	if refusal.UnavailableSince == nil || refusal.RetryStage != "download" || refusal.Latest.ID != refusal.RetryID {
		t.Fatal("потерян отказ", refusal)
	}
	waiting := queueArticle(t, ctx, l, "99502").ArticleID()
	temporary := queueArticle(t, ctx, l, "99503").ArticleID()
	queue(temporary, 0)
	work(503)
	work(503)
	failed := check(temporary, false)
	if failed.UnavailableSince != nil || failed.Latest.Attempts != 2 || failed.RetryID == 0 {
		t.Fatal("временный сбой", failed)
	}
	preview, err := l.PreviewBatch(ctx, 1)
	if err != nil || preview.Missing != 1 || preview.Count != 1 || preview.Waiting[0].ArticleID != waiting || preview.Cursor != preview.Waiting[0].Seq || preview.Failed != 1 || len(preview.Retries) != 1 || preview.Retries[0].ArticleID != temporary {
		t.Fatal("состав партии", preview, err)
	}
	if _, err := l.RetryBatch(ctx, map[source.ArticleID]int64{first: refusal.RetryID, temporary: failed.RetryID}, fixtureTime); !errors.Is(err, store.ErrConflict) {
		t.Fatal("принят смешанный повтор", err)
	}
	if p, err := l.Processing(ctx, 0, fixtureTime); err != nil || p.Counts["failed"] != 2 || p.Preview.Busy != 0 || p.Preview.Missing != 1 || p.Preview.Fingerprint != preview.Fingerprint {
		t.Fatal("изменились история или состав партии", p.Preview, err)
	}
	queue(first, refusal.RetryID)
	if c := check(first, false); !c.Busy || c.RetryID != 0 {
		t.Fatal("одиночный повтор не активен", c)
	}
	work(503)
	if c := check(first, false); c.Latest.State != "retry_wait" {
		t.Fatal("ожидание повтора", c.Latest)
	}
	work(503)
	c := check(first, true)
	if c.UnavailableSince == nil || *c.UnavailableSince != *refusal.UnavailableSince || c.CheckError != "HTTP 503" || c.RetryID == refusal.RetryID {
		t.Fatal("утрачены первый отказ или последняя проверка", c)
	}
	queue(first, c.RetryID)
	work(400)
	if c = check(first, false); c.RetryID == 0 || c.UnavailableSince == nil {
		t.Fatal("ошибка обработки должна остаться в работе", c)
	}
	if err := l.EnableSchedule(ctx, store.Schedule{Period: 1, Cap: 1, Zone: "UTC"}, fixtureTime); err != nil {
		t.Fatal(err)
	}
	last := queueArticle(t, ctx, l, "99504").ArticleID()
	queue(last, 0)
	work(403)
	c = check(last, true)
	if reason, err := l.Tick(ctx, fixtureTime+60000); err != nil || reason != "empty" {
		t.Fatal("таймер создал партию", reason, err)
	}
	if p, err := l.ActiveSchedule(ctx); err != nil || p == nil || p.Cursor != c.Seq {
		t.Fatal("не пройден хвост из отказов", p, err)
	}
	raw := []byte(`<article data-article-id="99504"><h1>Ручная копия</h1><div id="post-content-body"><p>Текст</p></div></article>`)
	if _, err := l.SaveBrowserHTML(ctx, last, 0, raw); err != nil {
		t.Fatal(err)
	}
	if recovered := check(last, false); !recovered.ManualPair || recovered.UnavailableSince == nil || recovered.Seq != c.Seq {
		t.Fatal("ручная копия после отказа", recovered)
	}

	// Отмена без HTML оставляет прежнюю цель повтора, даже если отказ перенесён из SQLite.
	legacy := queueArticle(t, ctx, l, "99505").ArticleID()
	queue(legacy, 0)
	work(410)
	for _, tc := range []struct {
		name, sql string
		missing   bool
	}{
		{"перенесённый отказ", `UPDATE jobs SET legacy_operation='process',legacy_stage='download',legacy_source_failure=true,legacy_updated_at=1 WHERE article_id=$1`, true},
		{"другой этап", `UPDATE jobs SET legacy_stage='verify' WHERE article_id=$1`, false},
		{"нет подтверждения", `UPDATE jobs SET legacy_stage='download',legacy_source_failure=NULL WHERE article_id=$1`, false},
		{"восстановлено подтверждение", `UPDATE jobs SET legacy_source_failure=true WHERE article_id=$1`, true},
		{"отмена", `WITH b AS (INSERT INTO batches(kind,created_at,state) VALUES ('manual',1,'stopped') RETURNING id)
			INSERT INTO jobs(article_id,operation_id,batch_id,html_origin,cancelled,finished_at) SELECT $1,'cancelled',id,'auto',true,clock_timestamp() FROM b`, true},
		{"резерв HTML", `UPDATE jobs SET html_size=1,html_key='reserved',html_sha256=repeat('0',64),metadata='{}' WHERE article_id=$1 AND cancelled`, false},
		{"неопубликованный HTML", `UPDATE jobs SET html_confirmed=true WHERE article_id=$1 AND cancelled`, false},
	} {
		t.Log(tc.name)
		if tag, err := conn.Exec(ctx, tc.sql, legacy); err != nil || tag.RowsAffected() != 1 {
			t.Fatal("подготовка", err)
		}
		check(legacy, tc.missing)
	}
	t.Run("план", func(t *testing.T) {
		ctx := t.Context()
		_, err := conn.Exec(ctx, `INSERT INTO articles(id,adapter,external_key,url,seq,checked_at,unavailable_since,check_error)
			SELECT lpad(to_hex(i),64,'0'),'example.org',i,'https://example.org/'||i,100+i,1,1,'отказ'
			FROM generate_series(1,5000) i;
			INSERT INTO jobs(article_id,operation_id,html_origin,finished_at,failure)
			SELECT id,'refusal:'||seq,'auto',now(),'unavailable' FROM articles WHERE seq>100;
			INSERT INTO jobs(article_id,operation_id,html_origin,finished_at,failure)
			SELECT id,'history:'||i,'auto',now(),'unavailable' FROM articles,generate_series(1,5000) i WHERE seq=101;
			INSERT INTO artifacts(article_id,kind,object_key,size,sha256,html_origin)
			SELECT article_id,'html',operation_id,1,repeat('0',64),'auto' FROM jobs WHERE operation_id LIKE 'history:%';
			INSERT INTO snapshots(article_id,operation_id,html_id,metadata)
			SELECT article_id,object_key,id,'{}' FROM artifacts WHERE object_key LIKE 'history:%';
			ANALYZE articles,jobs,artifacts,snapshots`)
		if err != nil {
			t.Fatal(err)
		}
		p, err := batchPreview(ctx, conn, 100, 0)
		if err != nil || p.Missing != 4999 || len(p.Retries) != 1 || p.Retries[0].Seq != 101 {
			t.Fatal("статья с историей без текущего снимка", p.Missing, len(p.Retries), err)
		}
		var plans []struct{ Plan feedLoadPlan }
		err = conn.QueryRow(ctx, `EXPLAIN (ANALYZE,FORMAT JSON) SELECT `+missingCopy+` `+jobCandidates+` WHERE a.seq>100`).Scan(&plans)
		if err != nil || len(plans) != 1 || plans[0].Plan.Rows != 5000 {
			t.Fatal("план отбора", err)
		}
		var checkScans func(feedLoadPlan)
		checkScans = func(p feedLoadPlan) {
			if p.Type == "Seq Scan" && p.Loops > 1 && (p.Relation == "jobs" || p.Relation == "snapshots" || p.Relation == "artifacts") {
				t.Errorf("полный проход по %s выполнен %.0f раз", p.Relation, p.Loops)
			}
			for _, child := range p.Plans {
				checkScans(child)
			}
		}
		checkScans(plans[0].Plan)
	})
}
