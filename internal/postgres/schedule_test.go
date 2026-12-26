//go:build slice

package postgres

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

func testSchedule(t *testing.T, ctx context.Context, l, second *Library) {
	t.Helper()
	tick := func(now int64, want string) {
		t.Helper()
		if got, err := l.Tick(ctx, now); err != nil || got != want {
			t.Fatalf("тик %d: %q, %v; нужен %q", now, got, err, want)
		}
	}
	check := func(boundary, cursor, next int64) int64 {
		t.Helper()
		p, err := second.ActiveSchedule(ctx)
		if err != nil || p == nil || p.Boundary != boundary || p.Cursor != cursor || p.NextAt != next || p.Period != 1 || p.Cap != 2 || p.Zone != "UTC" {
			t.Fatalf("расписание: %+v, %v; нужны граница %d, курсор %d, срок %d", p, err, boundary, cursor, next)
		}
		return p.ID
	}
	batch := func(due, now int64, reason string, first, last int64) int64 {
		t.Helper()
		var id int64
		err := l.conn.QueryRow(ctx, `SELECT b.id FROM public.timer_runs r JOIN public.batches b ON b.id=r.batch_id
			WHERE scheduled_at=$1 AND run_at=$2 AND reason=$3 AND first_seq=$4 AND last_seq=$5 AND b.kind='timer'
			AND (SELECT array_agg(a.seq ORDER BY j.job_no) FROM public.jobs j JOIN public.articles a ON a.id=j.article_id
				WHERE j.batch_id=b.id AND j.finished_at IS NULL)=ARRAY(SELECT generate_series($4::bigint,$5::bigint))`, due, now, reason, first, last).Scan(&id)
		if err != nil {
			t.Fatal("состав партии за срок", due, err)
		}
		return id
	}
	tick(100000, "disabled")
	base, err := l.Boundary(ctx)
	if err != nil {
		t.Fatal(err)
	}
	plan := store.Schedule{Period: 1, Zone: "UTC", Cap: 2}
	if err := l.EnableSchedule(ctx, plan, 100000); err != nil {
		t.Fatal(err)
	}
	first := check(base, base, 160000)
	for _, key := range []string{"99401", "99402", "99403"} {
		queueArticle(t, ctx, l, key)
	}
	busy := queueArticle(t, ctx, l, "99404")
	single, err := l.StartDownload(ctx, busy.ArticleID(), 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := second.EnableSchedule(ctx, plan, 110000); !errors.Is(err, store.ErrConflict) {
		t.Fatal("повторное включение", err)
	}
	tick(159999, "early")
	if _, err := l.conn.Exec(ctx, `ALTER TABLE public.schedules ADD CONSTRAINT force_failure CHECK (cursor=boundary)`); err != nil {
		t.Fatal(err)
	}
	var pgErr *pgconn.PgError
	if _, err := l.Tick(ctx, 160000); !errors.As(err, &pgErr) || pgErr.ConstraintName != "force_failure" {
		t.Fatal("ожидался отказ при записи курсора", err)
	}
	check(base, base, 160000)
	var clean bool
	if err := l.conn.QueryRow(ctx, `SELECT NOT EXISTS (SELECT FROM public.timer_runs) AND NOT EXISTS (SELECT FROM public.batches WHERE kind='timer')`).Scan(&clean); err != nil || !clean {
		t.Fatal("неполный откат", err)
	}
	if _, err := l.conn.Exec(ctx, `ALTER TABLE public.schedules DROP CONSTRAINT force_failure`); err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	results := make(chan string, 2)
	for _, lib := range []*Library{l, second} {
		go func() {
			<-start
			reason, err := lib.Tick(ctx, 160000)
			if err != nil {
				t.Error(err)
			}
			results <- reason
		}()
	}
	close(start)
	got := []string{<-results, <-results}
	slices.Sort(got)
	if !slices.Equal(got, []string{"early", "scheduled"}) {
		t.Fatal("конкурентный запуск", got)
	}
	id := batch(160000, 160000, "scheduled", base+1, base+2)
	tick(220000, "overlap")
	if err := l.ControlBatch(ctx, id, "pause", 230000); err != nil {
		t.Fatal(err)
	}
	tick(280000, "overlap")
	check(base, base+2, 340000)
	if err := l.ControlBatch(ctx, id, "stop", 300000); err != nil {
		t.Fatal(err)
	}
	tick(465000, "catchup")
	id = batch(460000, 465000, "catchup", base+3, base+3)
	check(base, base+4, 520000)
	if err := l.FailDownload(ctx, single, "http", nil); err != nil {
		t.Fatal(err)
	}
	if err := l.DisableSchedule(ctx, first); err != nil {
		t.Fatal(err)
	}
	if err := second.DisableSchedule(ctx, first); !errors.Is(err, store.ErrConflict) {
		t.Fatal("повторное выключение", err)
	}
	tick(520000, "disabled")
	if p, err := second.ActiveSchedule(ctx); err != nil || p != nil {
		t.Fatal("расписание не выключено", p, err)
	}
	if err := l.ControlBatch(ctx, id, "stop", 520000); err != nil {
		t.Fatal("выключение не должно останавливать партию", err)
	}
	before, _ := source.Resolve("https://habr.com/ru/articles/99405/")
	duringAddition(t, ctx, l, second, before, false, func() error {
		return second.EnableSchedule(ctx, plan, 520000)
	})
	if err := l.DisableSchedule(ctx, first); !errors.Is(err, store.ErrConflict) {
		t.Fatal("выключение из старой вкладки", err)
	}
	tick(580000, "empty")
	after, _ := source.Resolve("https://habr.com/ru/articles/99406/")
	duringAddition(t, ctx, l, second, after, false, func() error {
		got, err := second.Tick(ctx, 640000)
		if got != "scheduled" {
			t.Errorf("после commit нужен scheduled, получен %q", got)
		}
		return err
	})
	if check(base+5, base+6, 700000) == first {
		t.Fatal("повторное включение перезаписало расписание")
	}
	id = batch(640000, 640000, "scheduled", base+6, base+6)
	if err := l.ControlBatch(ctx, id, "pause", 650000); err != nil {
		t.Fatal(err)
	}
	var history bool
	err = l.conn.QueryRow(ctx, `SELECT count(*)=6 AND count(*) FILTER (WHERE schedule_id=$1)=4
		AND count(*) FILTER (WHERE reason='overlap')=2 AND count(*) FILTER (WHERE reason='empty')=1 FROM public.timer_runs`, first).Scan(&history)
	if err != nil || !history {
		t.Fatal("история запусков", err)
	}
}
