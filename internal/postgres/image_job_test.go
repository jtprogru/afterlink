//go:build slice

package postgres

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"testing"

	"github.com/jtprogru/afterlink/internal/article"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

func testImageJob(t *testing.T, ctx context.Context, l, second *Library) {
	t.Helper()
	addr := queueArticle(t, ctx, l, "71236")
	id := addr.ArticleID()
	start := func(snapshot int64) Job {
		t.Helper()
		j, err := l.createDownload(ctx, id, snapshot, true, rand.Text())
		if err != nil {
			t.Fatal(err)
		}
		return j
	}
	const image = "https://habrastorage.org/refill.png"
	hash, png := article.ImageHash(image), chart(t, 125)
	raw := []byte(`<article data-article-id="71236"><h1>Дозагрузка</h1><div id="post-content-body"><p>С сайта</p><img src="` + image + `"></div></article>`)
	auto, err := l.StartDownload(ctx, id, 0)
	if err != nil {
		t.Fatal(err)
	}
	if next, err := l.CheckpointHTML(ctx, auto, raw, source.Metadata{Title: "Дозагрузка"}); err != nil || next != auto {
		t.Fatal(err)
	}
	if _, _, err := l.ImageSource(ctx, auto); !errors.Is(err, store.ErrConflict) {
		t.Fatal("обычная загрузка вместо дозагрузки", err)
	}
	if err := l.FinishImages(ctx, auto, false); !errors.Is(err, store.ErrConflict) {
		t.Fatal("досрочное завершение загрузки", err)
	}
	if err := l.StageMarkdown(ctx, auto, []byte("С сайта"), true); err != nil {
		t.Fatal(err)
	}
	first, err := l.Publish(ctx, auto)
	if err != nil {
		t.Fatal(err)
	}
	j := start(first)
	if a, got, err := second.ImageSource(ctx, j); err != nil || a != addr || !bytes.Equal(got, raw) {
		t.Fatal("исходный HTML с сайта", a, err)
	}
	broken := *l
	broken.objects = brokenReads{l.objects}
	if _, got, err := broken.ImageSource(ctx, j); !errors.Is(err, io.ErrUnexpectedEOF) || got != nil {
		t.Fatal("недоступный HTML", err)
	}
	// PUT дошёл, но до проверки другой обработчик уже завершил задание.
	broken.objects = duringRead{l.objects, func() {
		if err := second.FinishImages(ctx, j, true); err != nil {
			t.Fatal(err)
		}
	}}
	if err := broken.SaveImage(ctx, j, hash, png, "image/png"); !errors.Is(err, store.ErrLease) {
		t.Fatal("запоздалое подтверждение PUT", err)
	}
	if _, _, err := l.ReadImage(ctx, id, first, hash); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("неподтверждённая картинка видна", err)
	}
	retry := start(first)
	if n, err := second.CachedImage(ctx, retry, hash); err != nil || n != int64(len(png)) {
		t.Fatal("не найден PUT предыдущей попытки", n, err)
	}
	if err := l.FinishImages(ctx, retry, false); err != nil {
		t.Fatal(err)
	}
	if got, _, err := second.ReadImage(ctx, id, first, hash); err != nil || !bytes.Equal(got, png) {
		t.Fatal("картинка автоматического снимка", err)
	}
	manualHTML := bytes.Replace(raw, []byte("С сайта"), []byte("Из браузера"), 1)
	manual, err := l.PrepareManual(ctx, id, first, manualHTML)
	if err != nil {
		t.Fatal(err)
	}
	manualPNG := chart(t, 230)
	if err := l.SaveImage(ctx, manual, hash, manualPNG, "image/png"); err != nil {
		t.Fatal(err)
	}
	last, err := l.Publish(ctx, manual)
	if err != nil {
		t.Fatal(err)
	}
	refill := start(last)
	checkRejected := func(job Job, want error) {
		t.Helper()
		if _, _, err := l.ImageSource(ctx, job); !errors.Is(err, want) {
			t.Fatal("источник", want, err)
		}
		if _, err := l.CachedImage(ctx, job, hash); !errors.Is(err, want) {
			t.Fatal("кеш", want, err)
		}
		if err := l.SaveImage(ctx, job, hash, manualPNG, "image/png"); !errors.Is(err, want) {
			t.Fatal("запись", want, err)
		}
		if err := l.FinishImages(ctx, job, false); !errors.Is(err, want) {
			t.Fatal("завершение", want, err)
		}
	}
	stale := refill
	stale.Token = "stale"
	checkRejected(stale, store.ErrLease)
	if _, err := second.conn.Exec(ctx, `UPDATE jobs SET expected_snapshot_id=$2 WHERE operation_id=$1`, refill.Operation, first); err != nil {
		t.Fatal(err)
	}
	checkRejected(refill, store.ErrConflict)
	if _, err := second.conn.Exec(ctx, `UPDATE jobs SET expected_snapshot_id=$2 WHERE operation_id=$1`, refill.Operation, last); err != nil {
		t.Fatal(err)
	}
	if a, got, err := l.ImageSource(ctx, refill); err != nil || a != addr || !bytes.Equal(got, manualHTML) {
		t.Fatal("исходный HTML из браузера", a, err)
	}
	if err := l.SaveImage(ctx, refill, hash, png, "image/png"); !errors.Is(err, store.ErrConflict) {
		t.Fatal("подмена картинки ручного снимка", err)
	}
	if n, err := l.CachedImage(ctx, refill, hash); err != nil || n != int64(len(manualPNG)) {
		t.Fatal("кеш ручного снимка", n, err)
	}
	if err := second.FinishImages(ctx, refill, false); err != nil {
		t.Fatal(err)
	}
	var unchanged bool
	err = l.conn.QueryRow(ctx, `SELECT current_snapshot_id=$2 AND revision=2
		AND (SELECT count(*) FROM snapshots WHERE article_id=$1)=3
		AND (SELECT count(*) FROM outbox WHERE article_id=$1)=2
		AND (SELECT count(*) FROM jobs WHERE article_id=$1 AND finished_at IS NOT NULL)=5
		AND (SELECT count(*) FROM jobs WHERE operation_id IN ($3,$4) AND images_incomplete)=2
		AND NOT EXISTS (SELECT FROM jobs WHERE operation_id IN ($5,$6) AND images_incomplete)
		FROM articles WHERE id=$1`, id, last, auto.Operation, j.Operation, retry.Operation, refill.Operation).Scan(&unchanged)
	if err != nil || !unchanged {
		t.Fatal("дозагрузка изменила текст, индекс или историю предупреждений", err)
	}
}
