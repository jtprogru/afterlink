package store

import (
	"errors"
	"math"
	"slices"
	"testing"
	"time"
)

func tickAt(t *testing.T, s *Store, now int64, want string) {
	t.Helper()
	if got, err := s.Tick(t.Context(), now); err != nil || got != want {
		t.Fatalf("tick %d = %q, %v; want %q", now, got, err, want)
	}
}

func TestTimerOnlyNew(t *testing.T) {
	ctx := t.Context()
	s := batchDB(t)
	batchArticles(t, s, 22, 23)
	tickAt(t, s, 100000, "disabled")
	plan := Schedule{Period: 1, Zone: "UTC", Cap: 2}
	if err := s.EnableSchedule(ctx, plan, 100000); err != nil {
		t.Fatal(err)
	}
	ids := batchArticles(t, s, 24, 26, 25)
	if err := s.EnableSchedule(ctx, plan, 110000); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	tickAt(t, s, 159999, "early")
	tickAt(t, s, 160000, "scheduled")
	page := batchPage(t, s)
	jobs := page.History[0].Jobs
	if len(page.Runs) != 1 || page.Schedule.Boundary != 2 || page.Schedule.Cursor != 4 || len(jobs) != 2 || jobs[0].ArticleID != ids[0] || jobs[1].ArticleID != ids[1] {
		t.Fatalf("first tick: %+v", page)
	}
	batchSQL(t, s, `UPDATE jobs SET state='succeeded'; UPDATE batches SET state='done'`)
	tickAt(t, s, 220000, "scheduled")
	page = batchPage(t, s)
	jobs = page.History[0].Jobs
	if len(jobs) != 1 || jobs[0].ArticleID != ids[2] || page.Runs[0].FirstSeq != 5 || page.Runs[0].LastSeq != 5 {
		t.Fatalf("second tick: %+v", page)
	}
	first := page.Schedule.ID
	if err := s.DisableSchedule(ctx, first); err != nil {
		t.Fatal(err)
	}
	if err := s.DisableSchedule(ctx, first); !errors.Is(err, ErrConflict) {
		t.Fatal("повторное выключение", err)
	}
	tickAt(t, s, 280000, "disabled")
	page = batchPage(t, s)
	if page.Schedule != nil || len(page.Runs) != 2 || page.History[0].State != "active" {
		t.Fatal(page)
	}
	batchArticles(t, s, 27)
	if err := s.EnableSchedule(ctx, plan, 280000); err != nil {
		t.Fatal(err)
	}
	if err := s.DisableSchedule(ctx, first); !errors.Is(err, ErrConflict) {
		t.Fatal("выключение из старой вкладки", err)
	}
	if p := batchPage(t, s).Schedule; p == nil || p.ID == first || p.Boundary != 6 {
		t.Fatal("не сохранилось новое расписание", p)
	}
}

func TestScheduleConcurrentAndRollback(t *testing.T) {
	ctx := t.Context()
	s := batchDB(t)
	if err := s.EnableSchedule(ctx, Schedule{Period: 1, Zone: "UTC", Cap: 1}, 100000); err != nil {
		t.Fatal(err)
	}
	ids := batchArticles(t, s, 22, 23, 24)
	if _, err := s.Enqueue(ctx, ids[0], "process", 0, 0, 110000); err != nil {
		t.Fatal(err)
	}
	if err := s.ControlBatch(ctx, 1, "pause", 120000); err != nil {
		t.Fatal(err)
	}
	batchSQL(t, s, `CREATE TRIGGER reject_update BEFORE UPDATE ON schedules BEGIN SELECT RAISE(ABORT,'stop'); END`)
	if _, err := s.Tick(ctx, 160000); err == nil {
		t.Fatal("expected database error")
	}
	page := batchPage(t, s)
	if len(page.History) != 1 || len(page.Runs) != 0 || page.Schedule.NextAt != 160000 || page.Schedule.Cursor != 0 {
		t.Fatalf("partial tick: %+v", page)
	}
	batchSQL(t, s, `DROP TRIGGER reject_update`)
	other, err := Open(ctx, s.Dir, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { rootOK(t, other.Close()) })
	start := make(chan struct{})
	results := make(chan string, 2)
	for _, db := range []*Store{s, other} {
		go func() {
			<-start
			reason, err := db.Tick(ctx, 160000)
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
		t.Fatal(got)
	}
	tickAt(t, s, 220000, "overlap")
	if err := s.ControlBatch(ctx, 2, "pause", 230000); err != nil {
		t.Fatal(err)
	}
	tickAt(t, s, 280000, "overlap")
	if err := s.ControlBatch(ctx, 2, "stop", 300000); err != nil {
		t.Fatal(err)
	}
	tickAt(t, s, 340000, "scheduled")
	page = batchPage(t, s)
	if len(page.Runs) != 4 || page.History[0].Jobs[0].ArticleID != ids[2] || page.History[1].Jobs[0].ArticleID != ids[1] {
		t.Fatal(page)
	}
}

func TestScheduleCatchupAndSkippedCursor(t *testing.T) {
	ctx := t.Context()
	s := batchDB(t)
	start := time.Date(2026, 3, 29, 0, 30, 0, 0, time.UTC).UnixMilli()
	plan := Schedule{Period: 60, Zone: "Europe/Berlin", Cap: math.MaxInt64}
	if err := s.EnableSchedule(ctx, plan, start); err != nil {
		t.Fatal(err)
	}
	if got, err := batchPage(t, s).Schedule.LocalTime(); err != nil || got != "29.03.2026 03:30:00 +0200" {
		t.Fatal(got, err)
	}
	batchArticles(t, s, 22, 23)
	batchSQL(t, s, `UPDATE articles SET status='check' WHERE seq=2`)
	const hour = 3600000
	tickAt(t, s, start+3*hour+5000, "catchup")
	tickAt(t, s, start+3*hour+10000, "early")
	p := batchPage(t, s)
	if p.Schedule.NextAt != start+4*hour || p.Schedule.Cursor != 2 || p.Runs[0].ScheduledAt != start+3*hour {
		t.Fatal(p)
	}
	if err := s.ControlBatch(ctx, 1, "stop", start+3*hour+11000); err != nil {
		t.Fatal(err)
	}
	batchSQL(t, s, `UPDATE articles SET status='waiting'`)
	tickAt(t, s, start+4*hour, "empty")
}

func TestScheduleZones(t *testing.T) {
	for _, z := range ScheduleZones() {
		if _, err := time.LoadLocation(z); err != nil {
			t.Fatal(err)
		}
	}
	for _, zone := range []string{"", "Local", "../UTC", "/etc/localtime", "US/Eastern", "GMT"} {
		if err := (Schedule{Period: 1, Zone: zone, Cap: 1}).Validate(); !errors.Is(err, ErrInvalid) {
			t.Fatal(zone, err)
		}
	}
}
