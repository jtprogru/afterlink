//go:build slice

package postgres

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jtprogru/afterlink/internal/search"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

// Запускать отдельно после TestSlice на его одноразовой установке.
func TestIndexAdmin(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	conn := connectSlice(t, ctx)
	l, err := Open(ctx, conn, sliceBucket(t, "afterlink-slice"))
	if err != nil {
		t.Fatal(err)
	}
	exec := func(sql string) {
		t.Helper()
		if _, err := conn.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	var now time.Time
	if err := conn.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
		t.Fatal(err)
	}
	l.outboxNow = &now
	if _, err := l.UpdateIndex(ctx); err != nil {
		t.Fatal(err)
	}
	addr, _ := source.Resolve("https://habr.com/ru/articles/42/")
	card, err := l.Card(ctx, addr.ArticleID())
	if err != nil || len(card.History) < 2 {
		t.Fatal("нужны редакции из TestSlice", err)
	}
	var total, parts int
	if err := conn.QueryRow(ctx, `SELECT count(s.md_id),(SELECT count(*) FROM public.search_parts)
		FROM public.articles a JOIN public.snapshots s ON s.id=a.current_snapshot_id`).Scan(&total, &parts); err != nil || parts == 0 {
		t.Fatal("исходный индекс", err)
	}
	status := func(lag, currentParts, pending, retry, leased, delayed int) {
		t.Helper()
		reader := *l
		reader.objects = brokenReads{l.objects}
		exec(`SET default_transaction_read_only=on`)
		got, err := reader.IndexStatus(ctx)
		exec(`RESET default_transaction_read_only`)
		want := fmt.Sprintf("markdown=%d indexed=%d lag=%d parts=%d outbox_pending=%d outbox_retry=%d outbox_leased=%d outbox_delayed=%d",
			total, total-lag, lag, currentParts, pending, retry, leased, delayed)
		if err != nil || got != want {
			t.Fatalf("статус %q, нужен %q: %v", got, want, err)
		}
	}
	hit := func() {
		t.Helper()
		h, ok, err := l.FindFirst(ctx, `"Последняя редакция"`)
		if err != nil || !ok || h.ID != card.ID || h.SnapshotID != card.Current.ID {
			t.Fatal("потеряна текущая цитата", err)
		}
	}
	status(0, parts, 0, 0, 0, 0)
	testAtomicGeneration(t, ctx, l, total)
	exec(`UPDATE public.outbox o SET delivered_at=NULL,attempts=0,next_at='epoch' FROM public.articles a
		WHERE o.article_id=a.id AND o.revision=a.revision`)
	exec(`ALTER TABLE public.outbox ADD CONSTRAINT force_rebuild_failure CHECK(delivered_at IS NULL) NOT VALID`)
	n, err := l.RebuildIndex(ctx)
	var pgErr *pgconn.PgError
	if n != 0 || !errors.As(err, &pgErr) || pgErr.ConstraintName != "force_rebuild_failure" {
		t.Fatal("ошибка подтверждения не отменила переключение", n, err)
	}
	status(0, parts, total, 0, 0, 0)
	var out bytes.Buffer
	observed := indexLog(ctx, &out)
	n, err = l.UpdateIndex(observed)
	exec(`ALTER TABLE public.outbox DROP CONSTRAINT force_rebuild_failure`)
	if n != 0 || !errors.As(err, &pgErr) || pgErr.ConstraintName != "force_rebuild_failure" {
		t.Fatal("отказ SQL при подтверждении", n, err)
	}
	if strings.Contains(out.String(), "index.delivered") || !strings.Contains(out.String(), "index.retry") || !strings.Contains(out.String(), `"reason":"database"`) || strings.Contains(out.String(), "force_rebuild_failure") {
		t.Fatal("отказ подтверждения: нужна отсрочка без доставки и без текста ошибки БД")
	}
	hit()
	if n, err := l.RebuildIndex(ctx); n != 0 || !errors.Is(err, store.ErrConflict) {
		t.Fatal("отсрочка повтора", n, err)
	}
	status(0, parts, total, total, 0, total)

	now = now.Add(time.Second)
	broken := *l
	broken.objects = damagedReader{l.objects, card.Current.MD.Key, store.ErrInvalid}
	if n, err := broken.RebuildIndex(ctx); n != 0 || !errors.Is(err, store.ErrInvalid) {
		t.Fatal("опубликовано неполное поколение", n, err)
	}
	status(0, parts, total, total, 0, 0)
	if n, err := broken.UpdateIndex(ctx); n != total-1 || !errors.Is(err, store.ErrInvalid) {
		t.Fatal("повреждённый Markdown не должен остановить остальные статьи", n, err)
	}
	hit()
	status(0, parts, 1, 1, 0, 1)
	now = now.Add(2 * time.Second)
	e, err := l.claimIndex(ctx, &now)
	if err != nil || e.article != card.ID {
		t.Fatal("аренда повтора", err)
	}
	if n, err := l.RebuildIndex(ctx); n != 0 || !errors.Is(err, store.ErrConflict) {
		t.Fatal("чужая работа выдана за полную пересборку", n, err)
	}
	status(0, parts, 1, 0, 1, 0)
	var owned bool
	if err := conn.QueryRow(ctx, `SELECT token=$2 AND lease_until=$3 AND attempts=3 FROM public.outbox WHERE event_id=$1`,
		e.id, e.token, now.Add(5*time.Minute)).Scan(&owned); err != nil || !owned {
		t.Fatal("изменена чужая аренда", err)
	}

	now = now.Add(5 * time.Minute)
	status(0, parts, 1, 1, 0, 0)
	exec(`UPDATE public.search_documents SET revision=revision+1000`)
	out.Reset()
	if n, err := l.RebuildIndex(observed); n != total || err != nil {
		t.Fatal("завышенная ревизия не исправлена", n, err)
	}
	if strings.Count(out.String(), "\n") != 1 || !strings.Contains(out.String(), `"event":"index.rebuild"`) || !strings.Contains(out.String(), `"duration_ms":`) {
		t.Fatal("на INFO нужен только итог пересборки с длительностью")
	}
	// Порча временных данных до переключения не должна повлиять на старый индекс.
	gap := *l
	reads := 0
	gap.objects = duringRead{l.objects, func() {
		reads++
		if reads == 2 {
			exec(`DELETE FROM pg_temp.rebuild_parts`)
		}
	}}
	if n, err := gap.RebuildIndex(ctx); n != 0 || !errors.Is(err, store.ErrConflict) {
		t.Fatal("потеряны части при пустом outbox", n, err)
	}
	status(0, parts, 0, 0, 0, 0)
	exec(`DELETE FROM public.search_parts`)
	exec(`UPDATE public.search_documents SET md_sha256='' WHERE article_id=(SELECT article_id FROM public.search_documents LIMIT 1)`)
	status(total, 0, 0, 0, 0, 0)
	for range 2 {
		reads := 0
		rebuild := *l
		rebuild.objects = duringRead{l.objects, func() { reads++ }}
		if n, err := rebuild.RebuildIndex(ctx); n != total || reads != total || err != nil {
			t.Fatal("повторная проверка всех текущих Markdown", n, reads, err)
		}
		status(0, parts, 0, 0, 0, 0)
		hit()
	}
	v := url.Values{"q": {`"Последняя редакция"`}}
	found, err := l.Find(ctx, v)
	if err != nil || len(found.Hits) != 1 || found.Hits[0].BlockNo == 0 {
		t.Fatal("нужна цитата в тексте", err)
	}
	if tag, err := conn.Exec(ctx, `DELETE FROM public.search_parts WHERE article_id=$1 AND block_no=0`, card.ID); err != nil || tag.RowsAffected() != 1 {
		t.Fatal("не удалена часть названия", err)
	}
	if r, err := l.Find(ctx, v); err != nil || r.Report.Changed != 1 || len(r.Hits) != 0 {
		t.Errorf("статья с неполным индексом попала в выдачу: lag=%d hits=%d err=%v", r.Report.Changed, len(r.Hits), err)
	}
	if _, err := l.Fragment(ctx, card.ID, card.Current.ID, found.Hits[0].BlockNo, search.MapVersion); !errors.Is(err, search.ErrChanged) {
		t.Error("фрагмент неполного индекса", err)
	}
	if n, err := l.QueueMissingIndex(ctx); err != nil || n != 1 {
		t.Fatal("не поставлена переиндексация", n, err)
	}
	l.outboxNow = nil
	if n, err := l.UpdateIndex(ctx); err != nil || n != 1 {
		t.Fatal("восстановление частей", n, err)
	}
	hit()
	l.outboxNow = &now
	t.Run("Markdown другой редакции", func(t *testing.T) {
		if _, err := conn.Exec(ctx, `UPDATE snapshots SET md_id=$2 WHERE id=$1`, card.Current.ID, card.History[1].MD.ID); err != nil {
			t.Fatal(err)
		}
		defer func() {
			if _, err := conn.Exec(ctx, `UPDATE snapshots SET md_id=$2 WHERE id=$1`, card.Current.ID, card.Current.MD.ID); err != nil {
				t.Error(err)
			}
		}()
		if n, err := l.QueueMissingIndex(ctx); n != 1 || err != nil {
			t.Error("подмена Markdown пропущена при планировании update", n, err)
		}
		if n, err := l.RebuildIndex(ctx); err == nil || n != 0 {
			t.Error("подмена Markdown не замечена при пересборке", n, err)
		}
		if r, err := l.Find(ctx, url.Values{"q": {"свежесть"}}); err != nil || len(r.Hits) != 0 || r.Report.Changed != 1 {
			t.Error("выдана старая цитата для новой версии", len(r.Hits), r.Report.Changed, err)
		}
		if data, err := l.ReadSnapshot(ctx, card.ID, card.Current.ID, "md"); err == nil || len(data) != 0 {
			t.Error("подмена Markdown в чтении снимка")
		}
		if snap, err := l.Snapshot(ctx, card.ID, card.Current.ID); err == nil && snap.MD.Validate() == nil {
			t.Error("подмена Markdown в карточке")
		}
	})
	now = now.Add(time.Second)
	if n, err := l.UpdateIndex(ctx); err != nil || n != 1 {
		t.Fatal("повтор после исправления связи", n, err)
	}
	status(0, parts, 0, 0, 0, 0)
	hit()
	if after, err := l.Card(ctx, card.ID); err != nil || !reflect.DeepEqual(card, after) {
		t.Fatal("изменилась история статьи", err)
	}
	testIndexCatchUp(t, ctx, l, total)
	testIndexDelivery(t, ctx, l)
}

func testIndexCatchUp(t *testing.T, ctx context.Context, l *Library, total int) {
	t.Helper()
	l.outboxNow = nil
	writer, err := l.Session(ctx, connectSlice(t, ctx))
	if err != nil {
		t.Fatal(err)
	}
	v := url.Values{"q": {"Догоняющая"}}
	before, err := l.Find(ctx, v)
	if err != nil || len(before.Hits) != 0 {
		t.Fatal("исходная выдача", err)
	}
	var edited source.ArticleID
	var revision int64
	const first = `SELECT a.id,a.revision` + currentMarkdown + `ORDER BY a.seq LIMIT 1`
	rebuild := *l
	rebuild.objects = duringRead{l.objects, func() {
		if edited != "" {
			return
		}
		if err := writer.conn.QueryRow(ctx, first).Scan(&edited, &revision); err != nil {
			t.Fatal("не найдена первая статья", err)
		}
		if err := writer.UpdateMetadata(ctx, edited, revision, "Догоняющая правка", "Автор"); err != nil {
			t.Fatal(err)
		}
		publishForIndex(t, ctx, writer, "87009", 0, "Догоняющая публикация")
	}}
	if n, err := rebuild.RebuildIndex(ctx); err != nil || n != total+1 {
		t.Fatal("не доставлены правка во время GET и новая публикация", n, err)
	}
	v.Set("generation", before.Generation)
	if r, err := l.Find(ctx, v); err != nil || !r.Changed || len(r.Hits) != 0 {
		t.Fatal("смешаны поколения", err)
	}
	v.Del("generation")
	if r, err := l.Find(ctx, v); err != nil || len(r.Hits) != 2 || r.Hits[0].ID != edited || r.Report.Changed != 0 {
		t.Fatal("отстаёт выдача", len(r.Hits), err)
	}

	// Поступление ещё одной статьи во втором проходе не продлевает команду бесконечно.
	reads := 0
	rebuild.objects = duringRead{l.objects, func() {
		reads++
		switch reads {
		case 1:
			publishForIndex(t, ctx, writer, "87010", 0, "Первый проход")
		case total + 2:
			publishForIndex(t, ctx, writer, "87011", 0, "Следующий проход")
		}
	}}
	if n, err := rebuild.RebuildIndex(ctx); !errors.Is(err, store.ErrConflict) || n != 0 {
		t.Fatal("поздняя публикация не замечена", n, err)
	}
	if n, err := writer.UpdateIndex(ctx); err != nil || n != 2 {
		t.Fatal("события двух проходов потеряны", n, err)
	}
	if c, err := l.indexCounts(ctx); err != nil || c.pending != 0 || c.indexed != int64(total+3) {
		t.Fatal("остались пропуски", c, err)
	}

	// Две смены редакции исчерпывают оба среза. Параллельная доставка не должна
	// маскировать устаревшую временную проекцию даже при пустом outbox.
	reads = 0
	rebuild.objects = duringRead{l.objects, func() {
		reads++
		if reads != 1 && reads != total+4 {
			return
		}
		if reads == 1 {
			if err := writer.conn.QueryRow(ctx, first).Scan(&edited, &revision); err != nil {
				t.Fatal(err)
			}
			publishForIndex(t, ctx, writer, "87012", 0, "Независимая публикация")
		}
		if err := writer.UpdateMetadata(ctx, edited, revision, fmt.Sprint("Правка ", reads), "Автор"); err != nil {
			t.Fatal(err)
		}
		revision++
		if reads > 1 {
			if n, err := writer.UpdateIndex(ctx); err != nil || n != 3 {
				t.Fatal("независимая доставка", n, err)
			}
		}
	}}
	if n, err := rebuild.RebuildIndex(ctx); !errors.Is(err, store.ErrConflict) || n != 0 {
		t.Error("принята устаревшая редакция", n, err)
	}
	if c, err := rebuild.indexCounts(ctx); err != nil || c.pending != 0 || c.indexed != int64(total+4) {
		t.Fatal("потеряна параллельная индексация", c, err)
	}
}
