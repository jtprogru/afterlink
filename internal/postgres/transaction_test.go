package postgres

import (
	"bytes"
	"context"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

// Только заранее заданные ответы. Никакого разбора SQL или состояния таблиц.
type pgStep struct {
	call, contains string
	args, row      []any
	rows           [][]any
	tag            string
	err            error
	cancel         context.CancelFunc
}

type pgScript struct {
	t     *testing.T
	steps []pgStep
}

func scripted(t *testing.T, steps ...pgStep) *Library {
	s := &pgScript{t: t, steps: steps}
	t.Cleanup(func() {
		if len(s.steps) != 0 && !t.Failed() {
			t.Errorf("пропущен вызов %s %s", s.steps[0].call, s.steps[0].contains)
		}
	})
	return &Library{id: "test", conn: &scriptConn{s: s}, objects: scriptObjects{s: s}}
}

func (s *pgScript) next(call, sql string, args ...any) pgStep {
	s.t.Helper()
	if len(s.steps) == 0 {
		s.t.Fatalf("лишний вызов %s %s", call, sql)
	}
	step := s.steps[0]
	s.steps = s.steps[1:]
	if call != step.call || !strings.Contains(sql, step.contains) || !reflect.DeepEqual(args, step.args) {
		s.t.Fatalf("получено %s %s %v, ожидалось %s %s %v", call, sql, args, step.call, step.contains, step.args)
	}
	if step.cancel != nil {
		step.cancel()
	}
	return step
}

type scriptObjects struct {
	Objects
	s *pgScript
}

func (b scriptObjects) Open(_ context.Context, key string) (io.ReadCloser, error) {
	step := b.s.next("open", "", key)
	if step.err != nil {
		return nil, step.err
	}
	return io.NopCloser(bytes.NewReader(step.row[0].([]byte))), nil
}

type scriptConn struct {
	connection
	s *pgScript
}

func (c *scriptConn) BeginTx(_ context.Context, opts pgx.TxOptions) (pgx.Tx, error) {
	if err := c.s.next("begin", "", opts).err; err != nil {
		return nil, err
	}
	return &scriptTx{s: c.s}, nil
}

func (c *scriptConn) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	return c.s.next("conn.row", sql, args...)
}

type scriptTx struct {
	pgx.Tx
	s      *pgScript
	closed bool
}

func (tx *scriptTx) Commit(ctx context.Context) error {
	tx.closed = true
	return tx.s.next("commit", "", ctx.Err()).err
}

func (tx *scriptTx) Rollback(ctx context.Context) error {
	// BeginTxFunc также вызывает отложенный Rollback уже закрытой транзакции.
	if tx.closed {
		return pgx.ErrTxClosed
	}
	tx.closed = true
	return tx.s.next("rollback", "", ctx.Err()).err
}

func (tx *scriptTx) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	return tx.s.next("row", sql, args...)
}

func (tx *scriptTx) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	step := tx.s.next("exec", sql, args...)
	return pgconn.NewCommandTag(step.tag), step.err
}

func (step pgStep) Scan(dest ...any) error {
	if step.err != nil {
		return step.err
	}
	if len(dest) != len(step.row) {
		return errors.New("неверное число столбцов")
	}
	for i, v := range step.row {
		reflect.ValueOf(dest[i]).Elem().Set(reflect.ValueOf(v))
	}
	return nil
}

func readMarker() pgStep {
	return pgStep{call: "open", args: []any{markerKey}, row: []any{marker("test")}}
}

func beginWrite() pgStep {
	return pgStep{call: "begin", args: []any{pgx.TxOptions{IsoLevel: pgx.ReadCommitted}}}
}

func lockLibrary() pgStep {
	return pgStep{call: "row", contains: "FOR UPDATE", args: []any{"test", SchemaVersion}, row: []any{true, true}}
}

func writeScript(t *testing.T, steps ...pgStep) *Library {
	return scripted(t, append([]pgStep{readMarker(), beginWrite(), lockLibrary()}, steps...)...)
}

func commit(err error) pgStep { return pgStep{call: "commit", args: []any{nil}, err: err} }
func rollback() pgStep        { return pgStep{call: "rollback", args: []any{nil}} }

func TestWriteAdmission(t *testing.T) {
	unavailable := errors.New("соединение недоступно")
	for _, name := range []string{"marker", "begin", "scan", "binding", "backup", "cancel", "timeout"} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var timeout time.Duration
			steps := []pgStep{readMarker(), beginWrite(), lockLibrary(), rollback()}
			var want error
			switch name {
			case "marker":
				steps, want = steps[:1], ErrBucket
				steps[0].err = unavailable
			case "begin":
				steps, want = steps[:2], unavailable
				steps[1].err = unavailable
			case "scan":
				steps[2].err, want = unavailable, ErrDatabase
			case "binding":
				steps[2].row[0], want = false, ErrBinding
			case "backup":
				steps[2].row[1], want = false, store.ErrConflict
			case "cancel":
				steps[2].cancel, steps[2].err, want = cancel, unavailable, context.Canceled
				steps[3].args = []any{context.Canceled}
			case "timeout":
				timeout, want = time.Nanosecond, context.DeadlineExceeded
				steps = append(steps[:2], rollback())
			}
			err := scripted(t, steps...).writeWithLockTimeout(ctx, timeout, func(pgx.Tx) error {
				t.Fatal("запись до допуска")
				return nil
			})
			if !errors.Is(err, want) {
				t.Fatal(err, want)
			}
		})
	}
}

func TestQueueArticleTransaction(t *testing.T) {
	id := source.ArticleID(strings.Repeat("a", 64))
	failure := errors.New("отказ записи")
	for _, tc := range []struct {
		name                     string
		current                  bool
		scanErr, commitErr, want error
	}{
		{"success", true, nil, nil, nil},
		{"stale", false, nil, nil, store.ErrConflict},
		{"conflict", true, pgx.ErrNoRows, nil, store.ErrConflict},
		{"insert", true, failure, nil, failure},
		{"commit", true, nil, failure, failure},
	} {
		t.Run(tc.name, func(t *testing.T) {
			steps := []pgStep{{call: "row", contains: "seq=$2", args: []any{id, int64(11)}, row: []any{tc.current}}}
			if tc.current {
				steps = append(steps, pgStep{call: "row", contains: "INSERT INTO public.jobs", args: []any{id, int64(7), "retry", int64(3)}, row: []any{int64(42)}, err: tc.scanErr})
			}
			if tc.current && tc.scanErr == nil {
				steps = append(steps, commit(tc.commitErr))
			} else {
				steps = append(steps, rollback())
			}
			job, err := writeScript(t, steps...).QueueArticle(t.Context(), id, "retry", 3, 7, 11)
			if !errors.Is(err, tc.want) || tc.want == nil && job != 42 || tc.want != nil && job != 0 {
				t.Fatal(job, err)
			}
		})
	}
}
