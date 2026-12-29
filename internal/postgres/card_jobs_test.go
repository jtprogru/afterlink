//go:build slice

package postgres

import (
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

func TestCardJobs(t *testing.T) {
	ctx := t.Context()
	conn := connectSlice(t, ctx)
	l, err := Open(ctx, conn, sliceBucket(t, "afterlink-slice"))
	if err != nil {
		t.Fatal(err)
	}
	id := queueArticle(t, ctx, l, "99870").ArticleID()
	card := func() store.ArticleCard {
		t.Helper()
		c, err := l.Card(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	queue := func(mode string, failed, expected int64, want error, seq ...int64) {
		t.Helper()
		jobID, err := l.QueueArticle(ctx, id, mode, failed, expected, seq...)
		if !errors.Is(err, want) {
			t.Fatalf("%s, ошибка №%d, снимок №%d, seq=%v: %v, ожидалось %v", mode, failed, expected, seq, err, want)
		}
		if err != nil && jobID != 0 || err == nil && (jobID == 0 || jobID != card().Latest.ID) {
			t.Fatalf("%s: неверный номер задания %d при ошибке %v", mode, jobID, err)
		}
	}
	finish := func(failure string) {
		t.Helper()
		tag, err := conn.Exec(ctx, `UPDATE jobs SET finished_at=$2,failure=nullif($3,'') WHERE article_id=$1 AND finished_at IS NULL`, id, time.UnixMilli(fixtureTime), failure)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatal("завершение задания", err)
		}
	}
	checkJob := func(retry int64, owner string, images, rebuild bool) {
		t.Helper()
		var ok bool
		err := conn.QueryRow(ctx, `SELECT coalesce(retry_of,0)=$2 AND coalesce(html_source,'')=$3 AND images_only=$4 AND rebuild=$5
			AND token IS NULL AND html_key IS NULL AND attempts=0 FROM jobs WHERE article_id=$1 AND finished_at IS NULL`, id, retry, owner, images, rebuild).Scan(&ok)
		if err != nil || !ok {
			t.Fatal("неверный источник или параметры задания", err)
		}
	}
	queue("browser", 0, 0, store.ErrInvalid)
	queue("rebuild", 0, 0, store.ErrInvalid)
	queue("refresh", 1, 0, store.ErrInvalid)
	queue("retry", 0, 0, store.ErrInvalid)
	queue("images", 0, 0, store.ErrConflict)
	queue("process", 0, 1, store.ErrConflict)
	queue("process", 0, 0, store.ErrInvalid, 0)
	queue("process", 0, 0, store.ErrInvalid, 1, 2)
	queue("process", 0, 0, store.ErrConflict, card().Seq+1)
	// INSERT возвращает job_no, а отложенный внешний ключ проверяется только при COMMIT.
	if _, err := conn.Exec(ctx, `ALTER TABLE public.jobs ADD CONSTRAINT reject_job_commit
		FOREIGN KEY (operation_id) REFERENCES public.articles(id) DEFERRABLE INITIALLY DEFERRED NOT VALID`); err != nil {
		t.Fatal(err)
	}
	job, err := l.QueueArticle(ctx, id, "process", 0, 0, card().Seq)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23503" || pgErr.ConstraintName != "reject_job_commit" || job != 0 {
		t.Fatal("ожидался откат задания при COMMIT", job, err)
	}
	var exists bool
	if err := conn.QueryRow(ctx, `SELECT EXISTS(SELECT FROM public.jobs WHERE article_id=$1)`, id).Scan(&exists); err != nil || exists {
		t.Fatal("после отката осталось задание", err)
	}
	if _, err := conn.Exec(ctx, `ALTER TABLE public.jobs DROP CONSTRAINT reject_job_commit`); err != nil {
		t.Fatal(err)
	}
	queue("process", 0, 0, nil)
	queue("refresh", 0, 0, store.ErrConflict)
	checkJob(0, "", false, false)
	if c := card(); !c.Busy || c.Latest.BatchID != 0 || c.Latest.UpdatedAt == 0 || c.Latest.Operation != "process" {
		t.Fatal("одиночная обработка", c.Latest)
	}
	var j Job
	err = conn.QueryRow(ctx, `UPDATE jobs SET token='test',lease_until=clock_timestamp()+interval '5 minutes'
		WHERE article_id=$1 AND finished_at IS NULL RETURNING operation_id,token`, id).Scan(&j.Operation, &j.Token)
	if err != nil {
		t.Fatal(err)
	}
	j, err = l.CheckpointHTML(ctx, j, []byte("<article>HTML</article>"), source.Metadata{Title: "Карточка"})
	if err != nil {
		t.Fatal(err)
	}
	if err := l.FailDownload(ctx, j, "convert", nil); err != nil {
		t.Fatal(err)
	}
	c := card()
	version, failed := c.Current.ID, c.Latest.ID
	if version == 0 || c.RetryID != failed || c.RetryError != downloadFailure("convert") || c.RetryStage != "convert" {
		t.Fatal("ошибка преобразования", c.Latest, c.RetryID, c.RetryError, c.RetryStage)
	}
	queue("process", 0, version, store.ErrConflict)
	queue("retry", failed+1, version, store.ErrConflict)
	queue("retry", failed, 0, store.ErrConflict)
	queue("retry", failed, version, store.ErrConflict, c.Seq+1)
	queue("retry", failed, version, nil, c.Seq)
	checkJob(failed, j.Operation, false, false)
	if c := card(); c.Latest.BatchID != 0 || c.RetryID != 0 || c.RetryError != "" || c.RetryStage != "" {
		t.Fatal("повтор уже выполняется", c.Latest, c.RetryID)
	}
	finish("convert")
	queue("retry", failed, version, store.ErrConflict)
	queue("images", 0, 0, store.ErrConflict)
	queue("images", 0, version, nil)
	checkJob(0, "", true, false)
	finish("http")
	c = card()
	if c.Latest.UpdatedAt != fixtureTime || c.RetryStage != "images" || c.RetryID != c.Latest.ID {
		t.Fatal("ошибка дозагрузки", c.Latest, c.RetryStage)
	}
	queue("retry", c.RetryID, version, nil)
	checkJob(c.RetryID, "", true, false)
	finish("")
	queue("retry", c.RetryID, version, store.ErrConflict)
	queue("process", 0, version, nil)
	checkJob(0, j.Operation, false, false)
	finish("convert")
	queue("refresh", 0, 0, store.ErrConflict)
	queue("refresh", 0, version, nil)
	checkJob(0, "", false, false)
	finish("http")
	if c := card(); c.RetryID != c.Latest.ID || c.RetryStage != "download" {
		t.Fatal("ошибка загрузки", c.Latest, c.RetryStage)
	}
	jobID, err := l.QueueRebuild(ctx, id, version)
	if err != nil {
		t.Fatal(err)
	}
	finish("convert")
	c = card()
	if c.Latest.Operation != "rebuild" || c.Latest.ID != jobID {
		t.Fatal("пересборка", c.Latest)
	}
	queue("retry", c.RetryID, version, nil)
	checkJob(c.RetryID, j.Operation, false, true)
	finish("convert")
	failed = card().RetryID
	batch, err := l.RetryBatch(ctx, map[source.ArticleID]int64{id: failed}, fixtureTime)
	if err != nil || batch == 0 || card().Latest.BatchID != batch {
		t.Fatal("повтор в партии", err)
	}
	checkJob(failed, j.Operation, false, true)
	finish("corrupt")
	if c := card(); c.RetryID != 0 || c.RetryError != "" || c.RetryStage != "" {
		t.Fatal("повтор с повреждённым HTML", c.RetryID)
	}
	// В TestSlice отказ сайта при обновлении ручной пары не отменил прежнюю ошибку извлечения.
	manual, err := source.Resolve("https://habr.com/ru/articles/99302/")
	if err != nil {
		t.Fatal(err)
	}
	id = manual.ArticleID()
	c = card()
	if !c.ManualPair || !c.Latest.SourceFailure || c.RetryID == 0 || c.RetryID == c.Latest.ID || c.RetryStage != "download" || c.RetryError != downloadFailure("extract") {
		t.Fatal("ошибка до отказа сайта", c.Latest, c.RetryID, c.RetryStage)
	}
	queue("process", 0, c.Current.ID, store.ErrConflict)
	queue("retry", c.Latest.ID, c.Current.ID, store.ErrConflict)
	if _, err := l.QueueRebuild(ctx, id, c.Current.ID); err != nil {
		t.Fatal(err)
	}
	finish("extract")
	if c := card(); c.RetryStage != "verify" {
		t.Fatal("повтор с локальным HTML", c.RetryStage)
	}
}
