//go:build slice

package postgres

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jtprogru/afterlink/internal/article"
	"github.com/jtprogru/afterlink/internal/httpclient"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
	"github.com/jtprogru/afterlink/internal/worker"
)

// An absent unconfirmed PUT permits a second GET. A changed page must not
// reuse the original reservation, even when its old PUT arrives late.
func testChangedPage(t *testing.T, ctx context.Context, l, second *Library) {
	t.Helper()
	addr := queueArticle(t, ctx, l, "99104")
	id := addr.ArticleID()
	const old = `<article data-article-id="99104"><h1>Смена текста</h1><div id="post-content-body"><p>Было</p></div></article>`
	raw := old
	now := time.Date(2035, 5, 1, 0, 0, 0, 0, time.UTC)
	gets := 0
	client := &httpclient.Client{Now: func() time.Time { return now }, Policy: httpclient.DefaultPolicy(), Transport: sliceTransport(func(req *http.Request) (*http.Response, error) {
		gets++
		if gets > 2 || req.URL.String() != addr.URL {
			t.Fatal("лишний GET страницы")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(raw)), Header: http.Header{"Content-Type": {"text/html"}}}, nil
	})}
	first, err := l.StartDownload(ctx, id, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := l.FailDownload(ctx, first, "http", nil); err != nil {
		t.Fatal(err)
	}
	failed, err := l.Card(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	batch, err := l.RetryBatch(ctx, map[source.ArticleID]int64{id: failed.Latest.ID}, now.UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	var op string
	if err := l.conn.QueryRow(ctx, `SELECT operation_id FROM jobs WHERE batch_id=$1`, batch).Scan(&op); err != nil {
		t.Fatal(err)
	}
	var events bytes.Buffer
	ctx = indexLog(ctx, &events)
	broken := *l
	broken.objects = failedImagePut{l.objects}
	if got, err := worker.WorkOnce(ctx, &broken, client); !got || !errors.Is(err, io.ErrClosedPipe) {
		t.Fatal("обрыв до PUT", err)
	}
	var key string
	j := Job{Operation: op, BatchID: batch}
	if err := l.conn.QueryRow(ctx, `SELECT job_no,token,html_key FROM jobs WHERE operation_id=$1 AND NOT html_confirmed AND attempts=1`, op).Scan(&j.JobID, &j.Token, &key); err != nil {
		t.Fatal(err)
	}
	// Резерв уже заменён, даже если следующий PUT тоже оборвался.
	next, err := broken.CheckpointHTML(ctx, j, []byte(old+" "), source.Metadata{})
	if !errors.Is(err, io.ErrClosedPipe) || next.JobID == j.JobID || next.BatchID != batch {
		t.Fatal("потерян номер замены после обрыва PUT", next.JobID, next.BatchID, err)
	}
	if tag, err := l.conn.Exec(ctx, `UPDATE jobs SET lease_until=clock_timestamp() WHERE operation_id=$1 AND job_no=$2 AND token=$3 AND NOT html_confirmed AND attempts=1`, next.Operation, next.JobID, next.Token); err != nil || tag.RowsAffected() != 1 {
		t.Fatal("неверный владелец нового резерва", err)
	}
	raw = strings.Replace(old, "Было", "Стало", 1)
	now = now.Add(time.Minute)
	if got, err := worker.WorkOnce(ctx, second, client); err != nil || !got {
		t.Fatal("захват после обрыва", err)
	}
	card, err := l.Card(ctx, id)
	if err != nil || card.Current.MD.ID == 0 || card.Current.HTML.Key == key || card.Latest.Attempts != 2 || gets != 2 {
		t.Fatal("не создан новый резерв при изменении HTML", err)
	}
	decoder := json.NewDecoder(&events)
	for _, want := range []struct {
		event, outcome string
		job            int64
	}{
		{"job.claimed", "", j.JobID}, {"job.finished", "storage_error", j.JobID},
		{"job.claimed", "", next.JobID}, {"job.replaced", "", card.Latest.ID}, {"job.finished", "published", card.Latest.ID},
	} {
		var row map[string]any
		if decoder.Decode(&row) != nil || row["event"] != want.event || row["job_id"] != float64(want.job) || row["batch_id"] != float64(batch) ||
			want.outcome != "" && row["outcome"] != want.outcome || want.event == "job.replaced" && row["previous_job_id"] != float64(next.JobID) || want.outcome == "published" && row["snapshot_id"] != float64(card.Current.ID) {
			t.Fatal("цепочка замены задания расходится с БД", want.event, want.job)
		}
	}
	if decoder.More() {
		t.Fatal("лишние события при замене задания")
	}
	if err := l.objects.PutIfAbsent(ctx, key, []byte(old)); err != nil {
		t.Fatal(err)
	}
	if data, err := l.ReadSnapshot(ctx, id, card.Current.ID, "html"); err != nil || string(data) != raw {
		t.Fatal("поздний PUT изменил текущий текст", err)
	}
	var member bool
	err = l.conn.QueryRow(ctx, `SELECT count(*)=1 AND bool_and(job_no=$2 AND retry_of=$3) FROM jobs WHERE batch_id=$1 AND NOT superseded`,
		batch, card.Latest.ID, failed.Latest.ID).Scan(&member)
	if err != nil || !member {
		t.Fatal("смена резерва изменила состав партии", err)
	}
	var retained bool
	if err := l.conn.QueryRow(ctx, `SELECT html_key=$2 AND failure='changed' AND finished_at IS NOT NULL FROM jobs WHERE operation_id=$1`, op, key).Scan(&retained); err != nil || !retained {
		t.Fatal("потерян резерв старой операции", err)
	}
}

func testWork(t *testing.T, ctx context.Context, l, second *Library) {
	t.Helper()
	addr := queueArticle(t, ctx, l, "99103")
	id := addr.ArticleID()
	const image = "https://habrastorage.org/diagram.png"
	const html = `<article data-article-id="99103"><h1>Пауза издателя</h1><div id="post-content-body"><p>Текст доступен до дозагрузки.</p><img src="` + image + `" alt="Диаграмма"></div></article>`
	png := chart(t, 155)
	now := time.Date(2036, 1, 1, 0, 0, 0, 0, time.UTC)
	var pages, images int
	client := &httpclient.Client{Now: func() time.Time { return now }, Policy: httpclient.DefaultPolicy(), Random: func(lo, hi int64) int64 { return lo }}
	client.Transport = sliceTransport(func(req *http.Request) (*http.Response, error) {
		if l.sliceConn().PgConn().TxStatus() != 'I' || second.sliceConn().PgConn().TxStatus() != 'I' {
			t.Fatal("SQL во время загрузки")
		}
		status, kind, body := 200, "text/html", html
		switch req.URL.String() {
		case addr.URL:
			pages++
			switch pages {
			case 1:
				status = 503
			case 2:
				status = 429
			case 3:
				now = now.Add(10 * time.Second)
			default:
				status = 429
			}
		case image:
			images++
			kind, body = "image/png", string(png)
			if images == 1 {
				status = 429
			}
		default:
			t.Fatal("лишний запрос")
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{"Content-Type": {kind}, "Retry-After": {"30"}}}, nil
	})
	var log bytes.Buffer
	once := func(s *Library, want bool) {
		t.Helper()
		log.Reset()
		got, err := worker.WorkOnce(indexLog(ctx, &log), s, client)
		if err != nil || got != want {
			t.Fatal("захват", got, want, err)
		}
		if !got && log.Len() != 0 {
			t.Fatal("событие без захвата")
		}
	}
	check := func(state string, attempts int, until int64) {
		t.Helper()
		c, err := second.Card(ctx, id)
		if err != nil || c.Latest.State != state || c.Latest.Attempts != attempts || c.Latest.NextAt != until {
			t.Fatal("состояние очереди", c.Latest.State, c.Latest.Attempts, c.Latest.NextAt, err)
		}
		if state == "queued" {
			return
		}
		var claim, result map[string]any
		d := json.NewDecoder(&log)
		if d.Decode(&claim) != nil || d.Decode(&result) != nil || d.More() || claim["event"] != "job.claimed" || result["event"] != "job.finished" || claim["job_id"] != float64(c.Latest.ID) || result["job_id"] != claim["job_id"] || result["attempts_used"] != float64(attempts) {
			t.Fatal("захват или итог расходится с БД", state)
		}
		if until != 0 && result["next_at"] != time.UnixMilli(until).UTC().Format(time.RFC3339Nano) || until == 0 && result["next_at"] != nil {
			t.Fatal("неверный срок повтора", state)
		}
	}
	op, err := l.EnqueueDownload(ctx, id, 0)
	if err != nil {
		t.Fatal(err)
	}
	check("queued", 0, 0)
	for attempt := 1; attempt <= 2; attempt++ {
		once(l, true)
		check("retry_wait", attempt, now.Add(30*time.Second).UnixMilli())
		card, err := second.Card(ctx, id)
		if err != nil || card.CheckedAt == nil || card.UnavailableSince != nil || card.CheckError != []string{"HTTP 503", "HTTP 429"}[attempt-1] {
			t.Errorf("временный отказ №%d не отражён в проверке оригинала: %q, %v", attempt, card.CheckError, err)
		}
		now = now.Add(30*time.Second - time.Millisecond)
		once(second, false)
		if pages != attempt {
			t.Fatal("повтор раньше срока")
		}
		now = now.Add(time.Millisecond)
	}
	once(second, true)
	check("succeeded", 3, 0)
	c, err := l.Card(ctx, id)
	if err != nil || c.CheckedAt == nil || c.CheckError != "" || c.Current.MD.ID == 0 || len(c.History) != 2 || c.Latest.Warning == "" || pages != 3 || images != 1 {
		t.Fatal("публикация текста при 429 картинки", pages, images, err)
	}
	version := c.Current.ID
	if _, err := l.EnqueueImages(ctx, id, c.History[1].ID); !errors.Is(err, store.ErrConflict) {
		t.Fatal("дозагрузка устаревшей версии", err)
	}
	if _, err := l.EnqueueImages(ctx, id, version); err != nil {
		t.Fatal(err)
	}
	once(l, false)
	now = now.Add(30 * time.Second)
	once(second, true)
	check("succeeded", 0, 0)
	now = now.Add(10 * time.Second)
	if _, err := l.EnqueueImages(ctx, id, version); err != nil {
		t.Fatal(err)
	}
	once(l, true)
	if data, _, err := second.ReadImage(ctx, id, version, article.ImageHash(image)); err != nil || !bytes.Equal(data, png) || pages != 3 || images != 2 {
		t.Fatal("кеш дозагрузки", pages, images, err)
	}
	var ok bool
	err = l.conn.QueryRow(ctx, `SELECT current_snapshot_id=$2 AND revision=1 AND (SELECT count(*) FROM snapshots WHERE article_id=$1)=2
   AND (SELECT count(*) FROM outbox WHERE article_id=$1)=1 AND (SELECT attempts=3 AND images_incomplete FROM jobs WHERE operation_id=$3)
   FROM articles WHERE id=$1`, id, version, op).Scan(&ok)
	if err != nil || !ok {
		t.Fatal("дозагрузка изменила историю", err)
	}
	client.Policy.MaxAttempts = 1
	if _, err := l.EnqueueDownload(ctx, id, version); err != nil {
		t.Fatal(err)
	}
	once(l, true)
	check("failed", 1, 0)
	c, err = second.Card(ctx, id)
	if err != nil || c.Error == "" || c.Current.ID != version {
		t.Fatal("потерян прежний текст после ошибки", err)
	}
	// The final 429 still blocks the next explicitly requested job. Preserve a delayed job for cold restore.
	if _, err := second.EnqueueDownload(ctx, id, version); err != nil {
		t.Fatal(err)
	}
	once(l, false)
	now = now.Add(30 * time.Second)
	client.Policy.MaxAttempts = 3
	once(second, true)
	check("retry_wait", 1, now.Add(30*time.Second).UnixMilli())
	if pages != 5 || images != 2 {
		t.Fatal("число обращений", pages, images)
	}
	t.Logf("очередь: %d GET HTML, %d GET изображения, 1 полная публикация, в копии 1 отложенное обновление", pages, images)
}
