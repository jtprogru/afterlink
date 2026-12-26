//go:build slice

package postgres

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jtprogru/afterlink/internal/store"
)

func testMetadata(t *testing.T, ctx context.Context, l, second *Library) {
	t.Helper()
	id, snapshot := publishForIndex(t, ctx, l, "87006", 0, "Базовая")
	if ok, err := l.IndexNext(ctx); err != nil || !ok {
		t.Fatal("первая редакция", err)
	}
	for _, title := range []string{" \t", "\x00", "\xff", strings.Repeat("я", 32769)} {
		if err := l.UpdateMetadata(ctx, id, 1, title, ""); !errors.Is(err, store.ErrInvalid) {
			t.Fatal("недопустимое название", err)
		}
	}
	if err := l.UpdateMetadata(ctx, id, 1, " Базовая\t", " "); err != nil {
		t.Fatal(err)
	}
	if _, err := l.conn.Exec(ctx, `ALTER TABLE public.outbox ADD CONSTRAINT force_metadata_failure CHECK(revision<>2) NOT VALID`); err != nil {
		t.Fatal(err)
	}
	if err := l.UpdateMetadata(ctx, id, 1, "Переименованная", "Автор"); err == nil {
		t.Fatal("нет отката правки при отказе outbox")
	}
	if _, err := l.conn.Exec(ctx, `ALTER TABLE public.outbox DROP CONSTRAINT force_metadata_failure`); err != nil {
		t.Fatal(err)
	}
	if hit, ok, err := second.FindFirst(ctx, "Базовая"); err != nil || !ok || hit.Title != "Базовая" || hit.Author != "" {
		t.Fatal("откат метаданных", hit, err)
	}
	if err := l.UpdateMetadata(ctx, id, 1, " Переименованная ", " Автор "); err != nil {
		t.Fatal(err)
	}
	if err := second.UpdateMetadata(ctx, id, 1, "Переименованная", "Автор"); !errors.Is(err, store.ErrConflict) {
		t.Fatal("устаревшая ревизия", err)
	}
	if _, ok, err := second.FindFirst(ctx, "Базовая"); err != nil || ok {
		t.Fatal("старая проекция после правки", err)
	}
	var now time.Time
	if err := l.conn.QueryRow(ctx, `SELECT clock_timestamp()+interval '1 day'`).Scan(&now); err != nil {
		t.Fatal(err)
	}
	worker := *l
	worker.outboxNow = &now
	worker.objects = duringRead{l.objects, func() {
		if err := second.UpdateMetadata(ctx, id, 2, "Переименованная", "Редактор"); err != nil {
			t.Fatal(err)
		}
	}}
	if ok, err := worker.IndexNext(ctx); ok || !errors.Is(err, store.ErrConflict) {
		t.Fatal("метаданные сменились во время чтения", err)
	}
	if ok, err := second.IndexNext(ctx); err != nil || !ok {
		t.Fatal("доставка новой ревизии без ожидания старой", err)
	}
	var consistent bool
	err := l.conn.QueryRow(ctx, `SELECT a.current_snapshot_id=$2 AND a.revision=3 AND s.metadata->>'Title'='Базовая'
		AND (SELECT count(*) FROM public.outbox WHERE article_id=a.id)=3
		AND EXISTS(SELECT FROM public.outbox WHERE article_id=a.id AND revision=2 AND delivered_at IS NULL)
		AND EXISTS(SELECT FROM public.outbox WHERE article_id=a.id AND revision=3 AND delivered_at IS NOT NULL)
		FROM public.articles a JOIN public.snapshots s ON s.id=a.current_snapshot_id WHERE a.id=$1`, id, snapshot).Scan(&consistent)
	if err != nil || !consistent {
		t.Fatal("ревизии, снимок и независимые подтверждения", err)
	}
	now = now.Add(time.Second)
	worker.objects = l.objects
	if ok, err := worker.IndexNext(ctx); err != nil || !ok {
		t.Fatal("доставка старого события", err)
	}
	hit, ok, err := l.FindFirst(ctx, "Переименованная")
	if err != nil || !ok || hit.SnapshotID != snapshot || hit.Title != "Переименованная" || hit.Author != "Редактор" {
		t.Fatal("актуальная проекция после старого события", hit, err)
	}
	_, next := publishForIndex(t, ctx, l, "87006", snapshot, "Следующая")
	if n, err := l.UpdateIndex(ctx); err != nil || n != 1 {
		t.Fatal("переход к новой редакции", n, err)
	}
	hit, ok, err = l.FindFirst(ctx, "Следующая")
	if err != nil || !ok || hit.SnapshotID != next || hit.Author != "" {
		t.Fatal("перенос старой правки на новый снимок", hit, err)
	}
}
