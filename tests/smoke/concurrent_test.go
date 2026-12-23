//go:build smoke

package smoke

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jtprogru/afterlink/internal/archive"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
	"golang.org/x/sys/unix"
)

// Race separate executables, not goroutines sharing a database/sql pool.
func (s *installation) race(name string, flags ...string) []string {
	t := s.t
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	a, b := s.command(ctx, name, flags...), s.command(ctx, name, flags...)
	var left, right strings.Builder
	a.Stdout = &left
	b.Stdout = &right
	check(t, a.Start())
	if err := b.Start(); err != nil {
		cancel()
		_ = a.Wait()
		t.Fatal(err)
	}
	errA, errB := a.Wait(), b.Wait()
	check(t, errA)
	check(t, errB)
	return []string{strings.TrimSpace(left.String()), strings.TrimSpace(right.String())}
}

func TestConcurrentProcesses(t *testing.T) {
	ctx := t.Context()
	app := newInstallation(t)
	app.cli(0, "init")
	db, err := store.Open(ctx, app.dir, false)
	check(t, err)
	defer func() { check(t, db.Close()) }()
	addr, err := source.Resolve("https://habr.com/ru/articles/42/")
	check(t, err)
	id, _, err := db.AddArticle(ctx, addr, 1)
	check(t, err)
	html, err := os.ReadFile("testdata/article42.html")
	check(t, err)
	artifact, err := archive.Put(ctx, app.dir, id, "html", "manual", html)
	check(t, err)
	check(t, db.EnqueueBrowser(ctx, artifact, 2))
	app.race("work-once")
	app.status("articles=1 succeeded=1 jobs=1 snapshots=2 attempts=0")
	app.cli(0, "search rebuild")
	lock, err := os.Open(filepath.Join(app.dir, "search.writer.lock"))
	check(t, err)
	defer func() { check(t, lock.Close()) }()
	check(t, unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB))
	app.cli(1, "search update")
	check(t, unix.Flock(int(lock.Fd()), unix.LOCK_UN))
	app.cli(0, "search update")
	check(t, db.EnableSchedule(ctx, store.Schedule{Period: 1, Zone: "UTC", Cap: 1}, 100000))
	another, err := source.Resolve("https://habr.com/ru/articles/43/")
	check(t, err)
	_, _, err = db.AddArticle(ctx, another, 100001)
	check(t, err)
	got := app.race("schedule-once", "--at", "1970-01-01T00:02:40Z")
	slices.Sort(got)
	if !slices.Equal(got, []string{"early", "scheduled"}) {
		t.Fatalf("slot outcomes: %q", got)
	}
	app.status("schedules=1 jobs=2 batches=2 queued=1 attempts=0")
	app.race("feeds poll")
	app.status("feeds=0 jobs=2 queued=1 attempts=0")
}
