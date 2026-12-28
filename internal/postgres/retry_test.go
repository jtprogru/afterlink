//go:build slice

package postgres

import (
	"context"
	"errors"
	"io"
	"io/fs"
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

func testRetryBatch(t *testing.T, ctx context.Context, l, second *Library) {
	t.Helper()
	a := queueArticle(t, ctx, l, "99301")
	id := a.ArticleID()
	const image = "https://habrastorage.org/retry.png"
	const html = `<article data-article-id="99301"><h1>Повтор преобразования</h1><div id="post-content-body"><p>Из архива</p><img src="` + image + `" alt="Схема"></div></article>`
	client := &httpclient.Client{Now: func() time.Time { return time.UnixMilli(1) }, Policy: httpclient.DefaultPolicy(), Transport: sliceTransport(func(*http.Request) (*http.Response, error) {
		t.Fatal("повтор загрузил страницу или картинку у издателя")
		return nil, io.ErrUnexpectedEOF
	})}
	var current int64
	for _, raw := range []string{html, strings.Replace(html, "Из архива", "Новая версия", 1)} {
		j, err := l.StartDownload(ctx, id, current)
		if err != nil {
			t.Fatal(err)
		}
		j, err = l.CheckpointHTML(ctx, j, []byte(raw), source.Metadata{Title: "Повтор преобразования"})
		if err != nil {
			t.Fatal(err)
		}
		if current != 0 {
			// Simulate a crash after the HTML PUT but before its acknowledgement.
			if _, err := l.conn.Exec(ctx, `UPDATE jobs SET html_confirmed=false,lease_until=clock_timestamp() WHERE operation_id=$1`, j.Operation); err != nil {
				t.Fatal(err)
			}
			j, err = second.Reclaim(ctx, j.Operation)
			if err != nil {
				t.Fatal(err)
			}
			j, err = second.CheckpointHTML(ctx, j, []byte(raw), source.Metadata{})
			if err != nil {
				t.Fatal(err)
			}
		}
		hash := article.ImageHash(image)
		if err := l.SaveImage(ctx, j, hash, chart(t, 80), "image/png"); err != nil {
			t.Fatal(err)
		}
		if err := l.FailDownload(ctx, j, "convert", nil); err != nil {
			t.Fatal(err)
		}
		before, err := l.Card(ctx, id)
		if err != nil || before.Latest.State != "failed" || before.Error == "" || current != 0 && before.Current.ID != current {
			t.Fatal("ошибка преобразования", err)
		}
		failed := before.Latest.ID
		if _, err := second.RetryBatch(ctx, map[source.ArticleID]int64{id: failed + 1}, 1); !errors.Is(err, store.ErrConflict) {
			t.Fatal("подменённый номер", err)
		}
		selected := map[source.ArticleID]int64{id: failed}
		batch, err := l.RetryBatch(ctx, selected, 1)
		if err != nil || batch == 0 {
			t.Fatal("повтор", err)
		}
		if _, err := second.RetryBatch(ctx, selected, 1); !errors.Is(err, store.ErrConflict) {
			t.Fatal("дубль", err)
		}
		broken := *second
		broken.objects = brokenReads{second.objects}
		if got, err := worker.WorkOnce(ctx, &broken, client); !got || !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatal("потерянный HTML не разрешает GET", got, err)
		}
		if tag, err := l.conn.Exec(ctx, `UPDATE jobs SET lease_until=clock_timestamp() WHERE batch_id=$1 AND retry_of=$2 AND token IS NOT NULL`, batch, failed); err != nil || tag.RowsAffected() != 1 {
			t.Fatal("потеря аренды при повторе", err)
		}
		if got, err := worker.WorkOnce(ctx, l, client); err != nil || !got {
			t.Fatal("локальное продолжение", got, err)
		}
		after, err := second.Card(ctx, id)
		if err != nil || after.Latest.State != "succeeded" || after.Latest.Attempts != 0 || after.Error != "" || after.Current.MD.ID == 0 || len(after.History) != len(before.History)+1 {
			t.Fatal("публикация", err, after.Latest)
		}
		if current == 0 && after.Current.HTML.ID != before.Current.HTML.ID {
			t.Fatal("повторно записан опубликованный HTML")
		}
		if data, err := l.ReadSnapshot(ctx, id, after.Current.ID, "html"); err != nil || string(data) != raw {
			t.Fatal("опубликована не та версия", err)
		}
		if _, _, err := second.ReadImage(ctx, id, after.Current.ID, hash); err != nil {
			t.Fatal("картинка недоступна", err)
		}
		if _, err := l.RetryBatch(ctx, selected, 1); !errors.Is(err, store.ErrConflict) {
			t.Fatal("повтор после успеха", err)
		}
		current = after.Current.ID
	}
	var valid bool
	err := l.conn.QueryRow(ctx, `SELECT count(*) FILTER(WHERE failure='convert')=2 AND count(html_key)=2 AND count(md_key)=2
		AND (SELECT count(*) FROM outbox WHERE article_id=$1)=2 FROM jobs WHERE article_id=$1`, id).Scan(&valid)
	if err != nil || !valid {
		t.Fatal("история ошибок или лишняя запись", err)
	}
	testRetryEligibility(t, ctx, l, id, current)
	testDamagedRetry(t, ctx, l, client, 0)
	testDamagedRetry(t, ctx, l, client, current)
}

func testRetryEligibility(t *testing.T, ctx context.Context, l *Library, id source.ArticleID, version int64) {
	t.Helper()
	fail := func(reason string) int64 {
		t.Helper()
		j, err := l.StartDownload(ctx, id, version)
		if err != nil {
			t.Fatal(err)
		}
		var check *store.PageCheck
		if reason == "unavailable" {
			check = &store.PageCheck{Message: "HTTP 403", Unavailable: true}
		}
		if err := l.FailDownload(ctx, j, reason, check); err != nil {
			t.Fatal(err)
		}
		c, err := l.Card(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return c.Latest.ID
	}
	old := fail("http")
	if _, err := l.EnqueueImages(ctx, id, version); err != nil {
		t.Fatal(err)
	}
	w, ok, err := l.ClaimWork(ctx, time.Date(2035, 10, 1, 0, 0, 0, 0, time.UTC).UnixMilli())
	if err != nil || !ok || !w.ImagesOnly {
		t.Fatal("дозагрузка", err)
	}
	if err := l.FinishImages(ctx, w.Publication, false); err != nil {
		t.Fatal(err)
	}
	if _, err := l.RetryBatch(ctx, map[source.ArticleID]int64{id: old}, 1); !errors.Is(err, store.ErrConflict) {
		t.Error("после успешной дозагрузки принят устаревший повтор", err)
	}
	id = queueArticle(t, ctx, l, "99302").ArticleID()
	j, err := l.PrepareManual(ctx, id, 0, []byte(`<article data-article-id="99302"><h1>Проверка обновления</h1><div id="post-content-body"><p>Из браузера</p></div></article>`))
	if err != nil {
		t.Fatal(err)
	}
	version, err = l.Publish(ctx, j)
	if err != nil {
		t.Fatal(err)
	}
	refusal := fail("unavailable")
	if _, err := l.RetryBatch(ctx, map[source.ArticleID]int64{id: refusal}, 1); !errors.Is(err, store.ErrConflict) {
		t.Fatal("отказ сайта принят в партию для ручной копии", err)
	}
	if c, err := l.Card(ctx, id); err != nil || c.Error != "" || !c.Latest.SourceFailure || !c.ManualPair || c.Current.ID != version ||
		c.CheckedAt == nil || c.UnavailableSince == nil || c.CheckError != "HTTP 403" {
		t.Error("после отказа сайта потеряна ручная пара или проверка оригинала", c.Current.ID, c.CheckError, err)
	}
	bad := fail("extract")
	fail("unavailable")
	if c, err := l.Card(ctx, id); err != nil || c.Error != downloadFailure("extract") {
		t.Error("утеряна предыдущая ошибка извлечения", err)
	}
	p, err := l.PreviewBatch(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.SelectedRetries(map[source.ArticleID]int64{id: bad}); err != nil {
		t.Error("неверный HTML ошибочно принят за отказ сайта", err)
	}
}

type missingHTML struct{ Objects }

func (b missingHTML) Open(ctx context.Context, key string) (io.ReadCloser, error) {
	if strings.HasSuffix(key, ".html") {
		return nil, fs.ErrNotExist
	}
	return b.Objects.Open(ctx, key)
}

func testDamagedRetry(t *testing.T, ctx context.Context, l *Library, client *httpclient.Client, version int64) {
	t.Helper()
	key, status := "99303", "check"
	if version != 0 {
		key, status = "99301", "saved"
	}
	id := queueArticle(t, ctx, l, key).ArticleID()
	j, err := l.StartDownload(ctx, id, version)
	if err != nil {
		t.Fatal(err)
	}
	j, err = l.CheckpointHTML(ctx, j, []byte(`<article data-article-id="`+key+`"><h1>Повреждение</h1><div id="post-content-body"><p>Тест</p></div></article>`), source.Metadata{Title: "Повреждение"})
	if err != nil {
		t.Fatal(err)
	}
	if err := l.FailDownload(ctx, j, "convert", nil); err != nil {
		t.Fatal(err)
	}
	c, err := l.Card(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = l.RetryBatch(ctx, map[source.ArticleID]int64{id: c.Latest.ID}, 1); err != nil {
		t.Fatal(err)
	}
	broken := *l
	broken.objects = missingHTML{l.objects}
	if ok, err := worker.WorkOnce(ctx, &broken, client); err != nil || !ok {
		t.Fatal("потерянный HTML заблокировал партию", err)
	}
	c, err = l.Card(ctx, id)
	if err != nil || c.Busy || c.Status != status || c.Latest.State != "failed" || version != 0 && c.Current.ID != version {
		t.Fatal("потерянный HTML не отмечен", err)
	}
	if _, err = l.RetryBatch(ctx, map[source.ArticleID]int64{id: c.Latest.ID}, 1); !errors.Is(err, store.ErrConflict) {
		t.Fatal("повтор с повреждённым HTML", err)
	}
}
