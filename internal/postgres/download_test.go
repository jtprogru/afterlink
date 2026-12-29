//go:build slice

package postgres

import (
	"bytes"
	"context"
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

type sliceTransport func(*http.Request) (*http.Response, error)

func (f sliceTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type interruptedImageUpload struct{ Objects }

func (b interruptedImageUpload) PutIfAbsent(ctx context.Context, key string, data []byte) error {
	if strings.HasSuffix(key, ".img") {
		return io.ErrClosedPipe
	}
	return b.Objects.PutIfAbsent(ctx, key, data)
}

func testDownload(t *testing.T, ctx context.Context, l, second *Library) {
	t.Helper()
	addr, err := source.Resolve("https://habr.com/ru/articles/75129/")
	if err != nil {
		t.Fatal(err)
	}
	id := addr.ArticleID()
	if _, err := l.AddArticles(ctx, []source.Address{addr}, fixtureTime); err != nil {
		t.Fatal(err)
	}
	const image = "https://habrastorage.org/a.png"
	png := string(chart(t, 255))
	raw := `<article data-article-id="75129"><h1>Как читать статью без сети: от первого снимка до обновления локальной копии с иллюстрациями</h1>
	<a class="tm-user-info__username">Редакция</a><time datetime="2026-03-10T12:00:00Z"></time>
	<div id="post-content-body"><h2>Что хранится в архиве</h2><p>Автозагрузка</p>
	<p>Локальная копия открывается без запроса к издателю. В истории версий можно посмотреть прежний текст и скачать исходный HTML.</p>
	<img src="` + image + `" alt="Число сохранённых статей за восемь дней">
	<h2>Повторные иллюстрации</h2><p>Эта диаграмма встречается дважды, но в архиве нужен один файл. У изображения с постороннего сайта остаётся только подпись.</p>
	<img src="` + image + `" alt="Повтор диаграммы"><img src="https://other.invalid/b.png" alt="Внешняя иллюстрация">
	<pre><code>` + strings.Repeat("long_identifier_", 40) + `</code></pre></div></article>`
	now := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	site := raw
	var pages, images int
	client := &httpclient.Client{Now: func() time.Time { return now }, Policy: httpclient.DefaultPolicy(), Transport: sliceTransport(func(r *http.Request) (*http.Response, error) {
		if l.sliceConn().PgConn().TxStatus() != 'I' || second.sliceConn().PgConn().TxStatus() != 'I' {
			t.Fatal("транзакция во время GET")
		}
		now = now.Add(time.Minute)
		kind, body := "text/html", site
		switch r.URL.String() {
		case addr.URL:
			pages++
		case image:
			images++
			kind, body = "image/png", png
		default:
			t.Fatal("посторонний GET")
		}
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {kind}}, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	job, err := l.StartDownload(ctx, id, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := second.StartDownload(ctx, id, 0); !errors.Is(err, store.ErrConflict) {
		t.Fatal("двойная загрузка", err)
	}
	broken := *l
	broken.objects = interruptedUpload{l.objects}
	if _, err := worker.Download(ctx, &broken, job, client); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatal("не дождались сбоя Markdown", err)
	}
	var checkpoint int64
	if err := l.conn.QueryRow(ctx, `SELECT j.checkpoint_id FROM jobs j JOIN articles a ON a.id=j.article_id WHERE j.operation_id=$1 AND j.finished_at IS NULL AND a.current_snapshot_id=j.checkpoint_id AND j.expected_snapshot_id=j.checkpoint_id AND a.revision=0 AND NOT EXISTS(SELECT FROM outbox WHERE article_id=a.id)`, job.Operation).Scan(&checkpoint); err != nil {
		t.Fatal("первый HTML потерян", err)
	}
	if got, err := l.ReadSnapshot(ctx, id, checkpoint, "html"); err != nil || string(got) != raw {
		t.Fatal("контрольная точка", err)
	}
	if _, err := l.ReadSnapshot(ctx, id, checkpoint, "md"); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("преждевременный Markdown", err)
	}
	if _, err := l.Publish(ctx, job); err == nil {
		t.Fatal("опубликована неполная пара")
	}
	if stats, err := l.WalkArchive(ctx, nil); err != nil || stats.NotUploaded != 108 {
		t.Fatal("неподтверждённый PUT заблокировал копию", stats, err)
	}
	if _, err := l.conn.Exec(ctx, `UPDATE jobs SET lease_until=clock_timestamp() WHERE operation_id=$1`, job.Operation); err != nil {
		t.Fatal(err)
	}
	resumed, err := second.Reclaim(ctx, job.Operation)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := worker.Download(ctx, l, job, client); !errors.Is(err, store.ErrLease) {
		t.Fatal("старый владелец", err)
	}
	snapshot, err := worker.Download(ctx, second, resumed, client)
	if err != nil || snapshot == 0 || snapshot == checkpoint || pages != 1 || images != 1 {
		t.Fatal("повтор с сайта или дубли", snapshot, pages, images, err)
	}
	if got, mime, err := l.ReadImage(ctx, id, snapshot, article.ImageHash(image)); err != nil || mime != "image/png" || string(got) != png {
		t.Fatal("иллюстрация", mime, err)
	}
	if _, err := l.UpdateIndex(ctx); err != nil {
		t.Fatal(err)
	}
	if hit, ok, err := l.FindFirst(ctx, "автозагрузка"); err != nil || !ok || hit.SnapshotID != snapshot {
		t.Fatal("индексация", err)
	}
	site = strings.Replace(raw, "Автозагрузка", "Обновление", 1)
	site = strings.Replace(site, `<img src="https://other.invalid/b.png" alt="Внешняя иллюстрация">`, "", 1)
	next, err := l.StartDownload(ctx, id, snapshot)
	if err != nil {
		t.Fatal(err)
	}
	broken.objects = interruptedImageUpload{l.objects}
	if _, err := worker.Download(ctx, &broken, next, client); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatal("ожидался обрыв PUT картинки", err)
	}
	original := png
	png = string(chart(t, 80))
	broken.objects = interruptedUpload{l.objects}
	if _, err := worker.Download(ctx, &broken, next, client); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatal("подмена картинки не должна прерывать загрузку до PUT Markdown", err)
	}
	var mdKey string
	if err := l.conn.QueryRow(ctx, `SELECT md_key FROM jobs WHERE operation_id=$1 AND images_incomplete`, next.Operation).Scan(&mdKey); err != nil {
		t.Fatal("нет предупреждения о пропущенной картинке", err)
	}
	var same bool
	if err := l.conn.QueryRow(ctx, `SELECT current_snapshot_id=$2 AND revision=1 AND (SELECT count(*) FROM snapshots WHERE article_id=$1)=2 FROM articles WHERE id=$1`, id, snapshot).Scan(&same); err != nil || !same {
		t.Fatal("неполное обновление заменило статью", err)
	}
	png = original
	last, err := worker.Download(ctx, l, next, client)
	if err != nil || pages != 2 || images != 4 || last == snapshot {
		t.Fatal(last, pages, images, err)
	}
	if err := l.conn.QueryRow(ctx, `SELECT md_key=$2 AND NOT images_incomplete FROM jobs WHERE operation_id=$1`, next.Operation, mdKey).Scan(&same); err != nil || !same {
		t.Fatal("повтор сменил резерв Markdown или оставил предупреждение после дозагрузки", err)
	}
	if md, err := l.ReadSnapshot(ctx, id, last, "md"); err != nil || !bytes.Contains(md, []byte("Обновление")) {
		t.Fatal("последняя версия", err)
	}
	if n, err := l.UpdateIndex(ctx); err != nil || n != 1 {
		t.Fatal("индексация обновления", n, err)
	}
	site = strings.Replace(raw, "75129", "99999", 1)
	failed, err := l.StartDownload(ctx, id, last)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := worker.Download(ctx, l, failed, client); err == nil {
		t.Fatal("нет отказа при подмене HTML")
	}
	if err := l.conn.QueryRow(ctx, `SELECT a.current_snapshot_id=$2 AND a.revision=2 AND j.finished_at IS NOT NULL AND j.failure IS NOT NULL FROM jobs j JOIN articles a ON a.id=j.article_id WHERE j.operation_id=$1`, failed.Operation, last).Scan(&same); err != nil || !same {
		t.Fatal("ошибка загрузки не зафиксирована", err)
	}
}
