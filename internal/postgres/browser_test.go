//go:build slice

package postgres

import (
	"context"
	"errors"
	"fmt"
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

func offlineRebuildClient(t *testing.T) *httpclient.Client {
	t.Helper()
	return &httpclient.Client{Policy: httpclient.DefaultPolicy(), Now: func() time.Time { return time.UnixMilli(1) }, Transport: sliceTransport(func(*http.Request) (*http.Response, error) {
		t.Fatal("пересборка обратилась к издателю")
		return nil, nil
	})}
}

func TestBrowserPublication(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	conn := connectSlice(t, ctx)
	l, err := Open(ctx, conn, sliceBucket(t, "afterlink-slice"))
	if err != nil {
		t.Fatal(err)
	}
	a, _ := source.Resolve("https://habr.com/ru/articles/86101/")
	id := a.ArticleID()
	if _, err := l.AddArticles(ctx, []source.Address{a}, fixtureTime); err != nil {
		t.Fatal(err)
	}
	raw := func(n int) []byte {
		return []byte(fmt.Sprintf(`<article data-article-id="86101"><h1>Ручная копия %d</h1><div id="post-content-body"><p>Библиотека для чтения</p><img src="https://habrastorage.org/missing.png"></div></article>`, n))
	}
	if _, err := l.SaveBrowserHTML(ctx, id, 0, []byte("not an article")); err == nil {
		t.Fatal("неверный HTML")
	}
	c, err := l.Card(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.SaveBrowserHTML(ctx, id, 0, raw(1), c.Seq+1); !errors.Is(err, store.ErrConflict) {
		t.Fatal("загрузка по чужому seq без снимка", err)
	}
	first, err := l.SaveBrowserHTML(ctx, id, 0, raw(1), c.Seq)
	if err != nil || first == 0 {
		t.Fatal(first, err)
	}
	if _, err := l.SaveBrowserHTML(ctx, id, 0, raw(2)); !errors.Is(err, store.ErrConflict) {
		t.Fatal("устаревшая форма", err)
	}
	broken := *l
	broken.objects = interruptedUpload{l.objects}
	if _, err := broken.SaveBrowserHTML(ctx, id, first, raw(2)); err == nil {
		t.Fatal("потерянный PUT")
	}
	if _, err := l.SaveBrowserHTML(ctx, id, first, raw(2)); !errors.Is(err, store.ErrConflict) {
		t.Fatal("не отнимать аренду", err)
	}
	c, err = l.Card(ctx, id)
	if err != nil || !c.Busy || !c.Latest.ResumeUpload || c.Current.ID != first {
		t.Fatal("пара после обрыва", err)
	}
	if _, err := conn.Exec(ctx, `UPDATE jobs SET lease_until=clock_timestamp() WHERE job_no=$1`, c.Latest.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := l.SaveBrowserHTML(ctx, id, first, raw(3)); !errors.Is(err, store.ErrConflict) {
		t.Fatal("подмена файла", err)
	}
	if _, err := l.SaveBrowserHTML(ctx, id, first, raw(2), c.Seq+1); !errors.Is(err, store.ErrConflict) {
		t.Fatal("возобновление по чужому seq", err)
	}
	second, err := l.SaveBrowserHTML(ctx, id, first, raw(2), c.Seq)
	if err != nil || second == first {
		t.Fatal("повтор загрузки", err)
	}
	c, err = l.Card(ctx, id)
	if err != nil || c.Busy || c.Latest.ResumeUpload || !c.ManualPair || len(c.History) != 2 || c.Current.ID != second {
		t.Fatal("повтор не завершил загрузку", err)
	}
	if _, err := l.QueueRebuild(ctx, id, first); !errors.Is(err, store.ErrConflict) {
		t.Fatal("чужая редакция", err)
	}
	if _, err := l.QueueRebuild(ctx, id, second, c.Seq+1); !errors.Is(err, store.ErrConflict) {
		t.Fatal("пересборка по чужому seq", err)
	}
	client := offlineRebuildClient(t)
	rebuild := func(c store.ArticleCard) store.ArticleCard {
		t.Helper()
		if _, err := l.QueueRebuild(ctx, c.ID, c.Current.ID); err != nil {
			t.Fatal(err)
		}
		if jobID, err := l.QueueRebuild(ctx, c.ID, c.Current.ID); jobID != 0 || !errors.Is(err, store.ErrConflict) {
			t.Fatal("дубль пересборки", err)
		}
		if taken, err := worker.WorkOnce(ctx, l, client); err != nil || !taken {
			t.Fatal("обработка", taken, err)
		}
		next, err := l.Card(ctx, c.ID)
		if err != nil || next.Busy || next.Latest.Operation != "rebuild" || next.Latest.State != "succeeded" || next.Current.HTML != c.Current.HTML || next.Current.MD.ID == c.Current.MD.ID || next.Current.MD.SHA256 != c.Current.MD.SHA256 || len(next.History) != len(c.History)+1 {
			t.Fatal("пересборка не переиспользовала HTML", next.Latest, err)
		}
		return next
	}
	if err := l.UpdateMetadata(ctx, id, 2, "Заголовок вручную", "Автор"); err != nil {
		t.Fatal(err)
	}
	manual := rebuild(rebuild(c))
	if !manual.ManualPair || manual.Meta.Title != "Заголовок вручную" || manual.Meta.Author != "Автор" {
		t.Fatal("пересборка потеряла происхождение или правки")
	}
	if _, err := l.QueueRebuild(ctx, id, manual.Current.ID); err != nil {
		t.Fatal(err)
	}
	broken.objects = missingHTML{l.objects}
	if taken, err := worker.WorkOnce(ctx, &broken, client); err != nil || !taken {
		t.Fatal("потерянный HTML остановил очередь", err)
	}
	if after, err := l.Card(ctx, id); err != nil || after.Busy || after.Status != "check" || after.Current.ID != manual.Current.ID || after.RetryID != 0 {
		t.Fatal("повреждение HTML при пересборке", err)
	}
	auto, _ := source.Resolve("https://habr.com/ru/articles/75129/")
	c, err = l.Card(ctx, auto.ArticleID())
	if err != nil {
		t.Fatal(err)
	}
	updated := rebuild(c)
	if hashes, err := l.ImageHashes(ctx, updated.Current.HTML); err != nil || len(hashes) == 0 {
		t.Fatal("потеря изображений", err)
	}
	testGenericBrowser(t, ctx, l, rebuild)
	if _, err := l.WalkArchive(ctx, nil); err != nil {
		t.Fatal(err)
	}
}

func testGenericBrowser(t *testing.T, ctx context.Context, l *Library, rebuild func(store.ArticleCard) store.ArticleCard) {
	t.Helper()
	a, err := source.Resolve("https://browser.example/posts/storage")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.AddArticles(ctx, []source.Address{a}, fixtureTime); err != nil {
		t.Fatal(err)
	}
	id := a.ArticleID()
	const head = `<link rel="canonical" href="/posts/storage">`
	raw := []byte(head + `<article><h1>Копия</h1><div itemprop="articleBody">` + strings.Repeat(`<p>`+strings.Repeat("Абзац статьи. ", 10)+`</p>`, 2) + `</div></article>`)
	if _, err := l.SaveBrowserHTML(ctx, id, 0, []byte(`<link rel="canonical" href="/other">`)); !errors.Is(err, source.ErrMismatchedID) {
		t.Fatal("принят чужой HTML", err)
	}
	v, err := l.SaveBrowserHTML(ctx, id, 0, raw)
	if err != nil {
		t.Fatal(err)
	}
	j, err := l.StartDownload(ctx, id, v)
	if err != nil {
		t.Fatal(err)
	}
	c := &httpclient.Client{Policy: httpclient.DefaultPolicy(), Now: func() time.Time { return time.UnixMilli(fixtureTime) }, Transport: sliceTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != a.URL {
			t.Fatal("чужой запрос")
		}
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/html"}}, Body: io.NopCloser(strings.NewReader(head + `<main>Включите JavaScript</main>`))}, nil
	})}
	if _, err := worker.Download(ctx, l, j, c); !errors.Is(err, source.ErrNoContent) {
		t.Fatal("обновление", err)
	}
	card, err := l.Card(ctx, id)
	if err != nil || !card.ManualPair || card.Current.ID != v || card.UnavailableSince != nil || card.CheckError != source.ErrNoContent.Error() {
		t.Fatal("потеряны копия или причина отказа", card.CheckError, err)
	}
	before := card.CheckError
	card = rebuild(card)
	if !card.ManualPair || card.CheckError != before {
		t.Fatal("пересборка изменила проверку сайта")
	}

	j, err = l.StartDownload(ctx, id, card.Current.ID)
	if err != nil {
		t.Fatal(err)
	}
	now := fixtureTime + 60_000
	if until, err := l.PageGate(j, 1).Reserve(ctx, []string{a.Adapter}, func() int64 { return now }, 100); err != nil || until != 0 {
		t.Fatal(until, err)
	}
	if _, err := l.conn.Exec(ctx, `UPDATE public.articles SET url=url||'/' WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	if cancelled, err := l.DeferDownload(ctx, j, now+100, a.URL, 1, nil); cancelled || !errors.Is(err, store.ErrInvalid) {
		t.Fatal("сохранён переход при подмене адреса", cancelled, err)
	}
	if _, _, err := l.DownloadSource(ctx, j); !errors.Is(err, store.ErrConflict) {
		t.Fatal("подмена адреса статьи", err)
	}
	if _, err := l.conn.Exec(ctx, `UPDATE public.articles SET url=$2 WHERE id=$1`, id, a.URL); err != nil {
		t.Fatal(err)
	}
	if err := l.FailDownload(ctx, j, "http", nil); err != nil {
		t.Fatal(err)
	}
}
