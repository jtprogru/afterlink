//go:build slice

package postgres

import (
	"context"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jtprogru/afterlink/internal/pgconfig"
	"github.com/jtprogru/afterlink/internal/rustfs"
)

func unusedSlice(t *testing.T) (*pgx.Conn, *rustfs.Client) {
	t.Helper()
	ctx := t.Context()
	probe := os.Getenv("AFTERLINK_SLICE_PROBE")
	cfg, bucket, err := pgconfig.Config("afterlink", true)
	if err != nil || cfg.Database != "afterlink_slice" || len(probe) != 32 {
		t.Fatal("выполните make storage-backup")
	}
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		t.Fatal("нет соединения с одноразовым стендом")
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	var owned bool
	if err := conn.QueryRow(ctx, `SELECT current_setting('afterlink.probe', true)=$1`, probe).Scan(&owned); err != nil || !owned {
		t.Fatal("БД не принадлежит этому запуску storage-backup")
	}
	if err := CheckUnused(ctx, conn, bucket); err != nil {
		t.Fatal(err)
	}
	return conn, bucket
}

func TestOccupiedTarget(t *testing.T) {
	ctx := t.Context()
	conn, bucket := unusedSlice(t)
	for _, ddl := range []string{`CREATE TABLE public.probe(id integer)`, `CREATE SCHEMA probe`, `CREATE TYPE public.probe AS ENUM ('probe')`} {
		t.Run(ddl, func(t *testing.T) {
			tx, err := conn.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := tx.Rollback(ctx); err != nil {
					t.Error(err)
				}
			}()
			if _, err := tx.Exec(ctx, ddl); err != nil {
				t.Fatal(err)
			}
			var ready, empty bool
			if err := tx.QueryRow(ctx, destination).Scan(&ready, &empty); err != nil || empty || ready {
				t.Fatal(ready, empty, err)
			}
		})
	}
	if err := CheckUnused(ctx, conn, bucket); err != nil {
		t.Fatal(err)
	}
}
