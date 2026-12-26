//go:build slice

package postgres

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

func makeRetryDue(t *testing.T, ctx context.Context, l *Library, id source.ArticleID) {
	t.Helper()
	tag, err := l.conn.Exec(ctx, `UPDATE public.outbox SET next_at=clock_timestamp()
		WHERE article_id=$1 AND delivered_at IS NULL AND token IS NULL AND attempts>0`, id)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatal("нет события для повтора", err)
	}
}

func publishForIndex(t *testing.T, ctx context.Context, l *Library, number string, expected int64, title string) (source.ArticleID, int64) {
	t.Helper()
	a, err := source.Resolve("https://habr.com/ru/articles/" + number + "/")
	if err != nil {
		t.Fatal(err)
	}
	if expected == 0 {
		if _, err := l.AddArticles(ctx, []source.Address{a}, fixtureTime); err != nil {
			t.Fatal(err)
		}
	}
	raw := `<article data-article-id="` + number + `"><h1>` + title + `</h1><div id="post-content-body"><p>Проверка доставки</p></div></article>`
	job, err := l.PrepareManual(ctx, a.ArticleID(), expected, []byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := l.Publish(ctx, job)
	if err != nil {
		t.Fatal(err)
	}
	return a.ArticleID(), snapshot
}

type failFirstRead struct {
	Objects
	failed bool
}

func (b *failFirstRead) Open(ctx context.Context, key string) (io.ReadCloser, error) {
	if key != markerKey && !b.failed {
		b.failed = true
		return nil, io.ErrUnexpectedEOF
	}
	return b.Objects.Open(ctx, key)
}

func testOutbox(t *testing.T, ctx context.Context, l, second *Library) {
	t.Helper()
	id, _ := publishForIndex(t, ctx, l, "87001", 0, "Отложенная")
	publishForIndex(t, ctx, l, "87002", 0, "Готовая")
	var now time.Time
	if err := l.conn.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
		t.Fatal(err)
	}
	first, other := *l, *second
	first.outboxNow, other.outboxNow = &now, &now
	first.objects = &failFirstRead{Objects: l.objects}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if n, err := first.UpdateIndex(canceled); n != 0 || !errors.Is(err, context.Canceled) {
		t.Fatal("отменённый ручной проход", n, err)
	}
	if n, err := first.UpdateIndex(ctx); n != 1 || !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatal("независимая доставка", n, err)
	}
	if _, ok, err := other.FindFirst(ctx, "Готовая"); err != nil || !ok {
		t.Fatal("отказ одной статьи остановил доставку", err)
	}
	now = now.Add(time.Second - time.Microsecond)
	if ok, err := other.IndexNext(ctx); err != nil || ok {
		t.Fatal("преждевременный повтор", err)
	}
	now = now.Add(time.Microsecond)
	first.objects = brokenReads{l.objects}
	if ok, err := first.IndexNext(ctx); ok || !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatal("повтор в срок", err)
	}
	var due time.Time
	err := l.conn.QueryRow(ctx, `SELECT next_at FROM public.outbox WHERE article_id=$1
		AND attempts=2 AND token IS NULL AND lease_until IS NULL AND delivered_at IS NULL`, id).Scan(&due)
	if err != nil || !due.Equal(now.Add(2*time.Second)) {
		t.Fatal("вторая отсрочка", due, err)
	}
	now = due
	first.objects = duringRead{l.objects, func() {
		if ok, err := other.IndexNext(ctx); err != nil || ok {
			t.Fatal("действующая аренда перехвачена", err)
		}
		now = now.Add(5 * time.Minute)
		if _, err := other.claimIndex(ctx, &now); err != nil {
			t.Fatal("перехват аренды", err)
		}
	}}
	if ok, err := first.IndexNext(ctx); ok || !errors.Is(err, store.ErrLease) {
		t.Fatal("просроченный владелец подтвердил доставку", err)
	}
	if _, ok, err := other.FindFirst(ctx, "Отложенная"); err != nil || ok {
		t.Fatal("индекс изменился без подтверждения", err)
	}
	if ok, err := other.IndexNext(ctx); err != nil || ok {
		t.Fatal("чужой повтор снял аренду", err)
	}
	now = now.Add(5 * time.Minute)
	first.objects = duringRead{brokenReads{l.objects}, func() { now = now.Add(5 * time.Minute) }}
	if ok, err := first.IndexNext(ctx); ok || !errors.Is(err, store.ErrLease) || !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatal("повтор без действующей аренды", err)
	}
	if ok, err := other.IndexNext(ctx); err != nil || !ok {
		t.Fatal("возврат после обрыва", err)
	}
	testBackgroundIndex(t, ctx, l, second)
	testMetadata(t, ctx, l, second)
}

func testBackgroundIndex(t *testing.T, ctx context.Context, l, second *Library) {
	t.Helper()
	publishForIndex(t, ctx, l, "87003", 0, "Ошибка")
	publishForIndex(t, ctx, l, "87004", 0, "Фоновая")
	publishForIndex(t, ctx, l, "87005", 0, "Отмена")
	worker := *l
	var now time.Time
	if err := l.conn.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
		t.Fatal(err)
	}
	worker.outboxNow = &now
	run, cancel := context.WithCancel(ctx)
	defer cancel()
	reads := 0
	worker.objects = &failFirstRead{Objects: duringRead{l.objects, func() {
		reads++
		if reads == 2 {
			cancel()
		}
	}}}
	if err := worker.RunIndexer(run); !errors.Is(err, context.Canceled) {
		t.Fatal("остановка фоновой доставки", err)
	}
	if _, ok, err := second.FindFirst(ctx, "Фоновая"); err != nil || !ok {
		t.Fatal("фоновая доставка остановилась на первой ошибке", err)
	}
	now = now.Add(5 * time.Minute)
	worker.objects = l.objects
	if n, err := worker.UpdateIndex(ctx); err != nil || n != 2 {
		t.Fatal("восстановление после ошибки и отмены", n, err)
	}
}
