//go:build slice

package postgres

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

func queueArticle(t *testing.T, ctx context.Context, l *Library, key string) source.Address {
	t.Helper()
	a, err := source.Resolve("https://habr.com/ru/articles/" + key + "/")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = l.AddArticles(ctx, []source.Address{a}, fixtureTime); err != nil {
		t.Fatal(err)
	}
	return a
}

func testQueue(t *testing.T, ctx context.Context, l, second *Library) {
	t.Helper()
	now := time.Date(2035, 1, 1, 0, 0, 0, 0, time.UTC).UnixMilli()
	at := func() int64 { return now }
	a := queueArticle(t, ctx, l, "99101")
	id := a.ArticleID()
	empty := func(ms int64) {
		t.Helper()
		if _, ok, err := second.ClaimWork(ctx, ms); ok || err != nil {
			t.Fatal("преждевременный захват", ok, err)
		}
	}
	empty(now)
	if _, err := l.EnqueueImages(ctx, id, 0); !errors.Is(err, store.ErrConflict) {
		t.Fatal("нет снимка", err)
	}
	op, err := l.EnqueueDownload(ctx, id, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := second.EnqueueDownload(ctx, id, 0); !errors.Is(err, store.ErrConflict) {
		t.Fatal("дубль задания", err)
	}
	type claim struct {
		w   store.Work
		ok  bool
		err error
	}
	results := make(chan claim, 2)
	for _, lib := range []*Library{l, second} {
		go func() { w, ok, err := lib.ClaimWork(ctx, now); results <- claim{w, ok, err} }()
	}
	x, y := <-results, <-results
	if x.err != nil || y.err != nil || x.ok == y.ok {
		t.Fatal("нужен один владелец", x.err, y.err)
	}
	if !x.ok {
		x = y
	}
	j := x.w.Publication
	if j.Operation != op || j.JobID == 0 || j.BatchID != 0 || j.Token == "" || x.w.Attempts != 0 || x.w.ImagesOnly {
		t.Fatal("неверное задание")
	}
	groups := []string{a.Adapter}
	if _, err := l.PageGate(j, 2).Reserve(ctx, groups, at, 100); err == nil {
		t.Fatal("попытка вне очереди")
	}
	if until, err := l.PageGate(j, 1).Reserve(ctx, groups, at, 100); err != nil || until != 0 {
		t.Fatal("первый допуск", until, err)
	}
	if until, err := l.PageGate(j, 2).Reserve(ctx, groups, at, 100); err != nil || until != now+100 {
		t.Fatal("ожидание группы", until, err)
	}
	testPageCheckRollback(t, ctx, l, second, j, now)
	if cancelled, err := l.DeferDownload(ctx, j, now+50, "https://habr.com/ru/articles/99102/", 1, nil); cancelled || !errors.Is(err, store.ErrInvalid) {
		t.Fatal("чужой переход", cancelled, err)
	}
	if cancelled, err := l.DeferDownload(ctx, j, now+50, a.URL, 1, nil); cancelled || err != nil {
		t.Fatal("отмена при переносе задания", cancelled, err)
	}
	if err := l.FailDownload(ctx, j, "http", &store.PageCheck{Message: "HTTP 400"}); !errors.Is(err, store.ErrLease) {
		t.Fatal("старая аренда", err)
	}
	if _, err := l.Reclaim(ctx, op); !errors.Is(err, store.ErrLease) {
		t.Fatal("обход срока", err)
	}
	empty(now + 99)
	now += 100
	w, ok, err := second.ClaimWork(ctx, now)
	if err != nil || !ok || w.Operation != op || w.JobID != j.JobID || w.Token == j.Token || w.Attempts != 1 || w.RedirectURL != a.URL || w.RedirectHops != 1 {
		t.Fatal("не сохранён переход", err)
	}
	if until, err := second.HTTPGate(w.Publication).Reserve(ctx, groups, at, 100); err != nil || until != 0 {
		t.Fatal("переход", until, err)
	}
	if _, err := l.conn.Exec(ctx, `UPDATE jobs SET lease_until=clock_timestamp() WHERE operation_id=$1`, op); err != nil {
		t.Fatal(err)
	}
	now += 100
	taken, ok, err := l.ClaimWork(ctx, now)
	if err != nil || !ok || taken.Token == w.Token || taken.Attempts != 1 || taken.RedirectHops != 0 || taken.RedirectURL != "" {
		t.Fatal("повтор списанного перехода", err)
	}
	if cancelled, err := second.DeferDownload(ctx, w.Publication, now+100, "", 0, &store.PageCheck{Message: "HTTP 503"}); cancelled || !errors.Is(err, store.ErrLease) {
		t.Fatal("потерянная аренда", cancelled, err)
	}
	if cancelled, err := l.DeferDownload(ctx, taken.Publication, now+500, "", 0, nil); cancelled || err != nil {
		t.Fatal("отмена при переносе задания", cancelled, err)
	}
	if c, err := l.Card(ctx, id); err != nil || c.CheckedAt != nil || c.CheckError != "" {
		t.Fatal("ожидание допуска или отозванная аренда изменили проверку сайта", err)
	}
	empty(now + 499)
	if _, err := l.EnqueueDownload(ctx, id, 0); !errors.Is(err, store.ErrConflict) {
		t.Fatal("дубль во время паузы", err)
	}
	b := queueArticle(t, ctx, l, "99102")
	other, err := l.EnqueueDownload(ctx, b.ArticleID(), 0)
	if err != nil {
		t.Fatal(err)
	}
	next, ok, err := l.ClaimWork(ctx, now)
	if err != nil || !ok || next.Operation != other {
		t.Fatal("пауза блокирует очередь", err)
	}
	if err := l.FailDownload(ctx, next.Publication, "http", nil); err != nil {
		t.Fatal(err)
	}
	last, ok, err := l.ClaimWork(ctx, now+500)
	if err != nil || !ok || last.Operation != op || last.Attempts != 1 {
		t.Fatal("срок повтора", err)
	}
	if err := l.FailDownload(ctx, last.Publication, "http", nil); err != nil {
		t.Fatal(err)
	}
	empty(now + 1000)
}

func testPageCheckRollback(t *testing.T, ctx context.Context, l, second *Library, j Job, now int64) {
	t.Helper()
	// Сбой второй записи, после UPDATE задания. Существующие статьи не трогаем.
	if _, err := l.conn.Exec(ctx, `ALTER TABLE public.articles ADD CONSTRAINT force_check_failure CHECK(check_error IS NULL) NOT VALID`); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := l.conn.Exec(ctx, `ALTER TABLE public.articles DROP CONSTRAINT force_check_failure`); err != nil {
			t.Error(err)
		}
	}()
	for _, retry := range []bool{true, false} {
		var err error
		if retry {
			_, err = l.DeferDownload(ctx, j, now+500, "", 0, &store.PageCheck{Message: "HTTP 503"})
		} else {
			err = l.FailDownload(ctx, j, "unavailable", &store.PageCheck{Message: "HTTP 403", Unavailable: true})
		}
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.ConstraintName != "force_check_failure" {
			t.Fatal("ожидался отказ записи проверки оригинала", retry, err)
		}
		var unchanged bool
		err = second.conn.QueryRow(ctx, `SELECT j.token=$2 AND j.lease_until IS NOT NULL AND j.attempts=1 AND j.next_at=0
			AND j.failure IS NULL AND j.finished_at IS NULL AND a.checked_at IS NULL AND a.check_error IS NULL AND a.unavailable_since IS NULL
			FROM public.jobs j JOIN public.articles a ON a.id=j.article_id WHERE j.operation_id=$1`, j.Operation, j.Token).Scan(&unchanged)
		if err != nil || !unchanged {
			t.Fatal("задание или проверка оригинала изменились после отката", retry, err)
		}
	}
}
