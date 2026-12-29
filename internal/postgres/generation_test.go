//go:build slice

package postgres

import (
	"context"
	"errors"
	"net/url"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func testAtomicGeneration(t *testing.T, ctx context.Context, l *Library, total int) {
	t.Helper()
	reader, err := l.Session(ctx, connectSlice(t, ctx))
	if err != nil {
		t.Fatal(err)
	}
	exec := func(sql string) {
		t.Helper()
		if _, err := reader.conn.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	exec(`UPDATE public.search_documents SET author_fold='старый индекс'`)
	v := url.Values{"q": {`"Последняя редакция"`}}
	before, err := reader.Find(ctx, v)
	if err != nil || len(before.Hits) != 1 {
		t.Fatal("нужна статья из старого индекса", err)
	}
	old := func(row pgx.Row) {
		t.Helper()
		var n int
		if err := row.Scan(&n); err != nil || n != total {
			t.Fatal("видна часть нового поколения", n, total, err)
		}
	}
	const countOld = `SELECT count(*) FROM public.search_documents WHERE author_fold='старый индекс'`
	build := *l
	reads := 0
	build.objects = duringRead{l.objects, func() {
		reads++
		if l.sliceConn().PgConn().TxStatus() != 'I' || l.sliceConn().PgConn().IsBusy() {
			t.Fatal("чтение объекта с открытым SQL")
		}
		old(reader.conn.QueryRow(ctx, countOld))
	}}
	cancelled, cancel := context.WithCancel(ctx)
	defer cancel()
	interrupted := build
	interrupted.objects = duringRead{build.objects, func() {
		if reads == 1 {
			cancel()
		}
	}}
	if n, err := interrupted.RebuildIndex(cancelled); !errors.Is(err, context.Canceled) || n != 0 {
		t.Fatal("прерванная сборка", n, err)
	}
	old(reader.conn.QueryRow(ctx, countOld))
	exec(`ALTER TABLE public.search_parts ADD CONSTRAINT late_failure CHECK(block_no<>1) NOT VALID`)
	n, err := build.RebuildIndex(ctx)
	exec(`ALTER TABLE public.search_parts DROP CONSTRAINT late_failure`)
	var pgErr *pgconn.PgError
	if n != 0 || !errors.As(err, &pgErr) || pgErr.ConstraintName != "late_failure" {
		t.Fatal("нет отказа на переносе частей", n, err)
	}
	old(reader.conn.QueryRow(ctx, countOld))
	if after, err := reader.Find(ctx, v); err != nil || after.Generation != before.Generation || len(after.Hits) != 1 {
		t.Fatal("ошибка переключила читателей", err)
	}
	tx, err := reader.conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	old(tx.QueryRow(ctx, countOld))
	if n, err := l.RebuildIndex(ctx); err != nil || n != total {
		t.Fatal("повтор после отказа", n, err)
	}
	old(tx.QueryRow(ctx, countOld))
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := reader.conn.QueryRow(ctx, countOld).Scan(&left); err != nil || left != 0 {
		t.Fatal("остались старые проекции", left, err)
	}
	v.Set("generation", before.Generation)
	if r, err := reader.Find(ctx, v); err != nil || !r.Changed || len(r.Hits) != 0 {
		t.Fatal("страница пересекла границу поколения", err)
	}
	v.Del("generation")
	reader.objects = duringRead{reader.objects, func() {
		if n, err := l.RebuildIndex(ctx); err != nil || n != total {
			t.Fatal("переключение во время проверки цитаты", n, err)
		}
	}}
	if r, err := reader.Find(ctx, v); err != nil || !r.Changed || len(r.Hits) != 0 || r.More {
		t.Fatal("не замечено переключение при чтении выдачи", err)
	}
}
