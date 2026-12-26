//go:build slice

package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"testing"

	"github.com/jtprogru/afterlink/internal/store"
)

func TestBackupGuard(t *testing.T) {
	ctx := t.Context()
	c := connectSlice(t, ctx)
	other := connectSlice(t, ctx)
	if err := LockOffline(ctx, c); !errors.Is(err, store.ErrConflict) {
		t.Fatal("не замечен другой сеанс", err)
	}
	// Close не дожидается, пока PostgreSQL освободит серверный процесс.
	disconnect := func(from, observer *pgx.Conn) {
		t.Helper()
		pid := from.PgConn().PID()
		if err := from.Close(ctx); err != nil {
			t.Fatal(err)
		}
		wait, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		for active := true; active; {
			if err := observer.QueryRow(wait, `SELECT EXISTS(SELECT FROM pg_stat_activity WHERE pid=$1)`, pid).Scan(&active); err != nil {
				t.Fatal(err)
			}
		}
	}
	disconnect(other, c)
	if err := LockOffline(ctx, c); err != nil {
		t.Fatal("блокировка без других сеансов", err)
	}
	other = connectSlice(t, ctx)
	l, err := Open(ctx, other, sliceBucket(t, "afterlink-slice"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.Boundary(ctx); !errors.Is(err, store.ErrConflict) {
		t.Fatal("запись не заблокирована", err)
	}
	disconnect(c, other)
	if _, err := l.Boundary(ctx); err != nil {
		t.Fatal("запись осталась заблокирована", err)
	}
}
