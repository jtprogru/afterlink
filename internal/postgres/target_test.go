//go:build storage

package postgres

import (
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestOccupiedTarget(t *testing.T) {
	ctx := t.Context()
	if err := CheckEmpty(ctx); err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(ctx, "host=127.0.0.1 port=15432 user=afterlink dbname=afterlink_test sslmode=disable")
	if err != nil {
		t.Fatal("соединение со стендом")
	}
	defer func() { _ = conn.Close(ctx) }()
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
	if err := CheckEmpty(ctx); err != nil {
		t.Fatal(err)
	}
}
