// Package postgres implements the PostgreSQL storage adapter.
package postgres

import (
	"context"
	"errors"
	"os"
	"time"

	"github.com/jackc/pgx/v5"
)

// CheckEmpty checks a dedicated local database. No DDL or application tables are read.
func CheckEmpty(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if os.Getenv("PGSERVICE") != "" || os.Getenv("PGPASSWORD") == "" {
		return errors.New("нужны клиентские настройки PostgreSQL стенда из client.env")
	}
	cfg, err := pgx.ParseConfig("sslmode=disable")
	if err != nil || cfg.Host != "127.0.0.1" || cfg.Port != 15432 || cfg.Database != "afterlink_test" || cfg.User != "afterlink" || cfg.Password == "" || len(cfg.Fallbacks) != 0 {
		return errors.New("проверьте параметры PostgreSQL стенда")
	}
	cfg.RuntimeParams = map[string]string{"default_transaction_read_only": "on", "search_path": "pg_catalog"}
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return errors.New("не удалось подключиться к PostgreSQL")
	}
	defer func() { _ = conn.Close(ctx) }()
	return checkEmpty(ctx, conn)
}

func checkEmpty(ctx context.Context, conn *pgx.Conn) error {
	var ready, empty bool
	err := pgx.BeginTxFunc(ctx, conn, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SET LOCAL search_path = pg_catalog"); err != nil {
			return err
		}
		return tx.QueryRow(ctx, destination).Scan(&ready, &empty)
	})
	if err != nil || !ready {
		return errors.New("проверьте целевую БД: нужны PostgreSQL 19, UTF-8 и права роли afterlink")
	}
	if !empty {
		return errors.New("целевая БД PostgreSQL не пуста")
	}
	return nil
}

// pg_depend also covers functions and types, not just public tables visible to this role.
const destination = `SELECT current_setting('server_version_num')::int/10000=19
	AND current_setting('server_encoding')='UTF8' AND current_setting('transaction_read_only')='on'
	AND current_user='afterlink' AND NOT rolsuper AND NOT rolcreatedb AND NOT rolcreaterole
	AND has_schema_privilege('public','CREATE') AND NOT pg_is_in_recovery(),
	NOT EXISTS (SELECT FROM pg_namespace WHERE nspname !~ '^pg_' AND nspname NOT IN ('public','information_schema'))
	AND NOT EXISTS (SELECT FROM pg_depend WHERE refclassid='pg_namespace'::regclass AND refobjid='public'::regnamespace)
	AND NOT EXISTS (SELECT FROM pg_largeobject_metadata)
	FROM pg_roles WHERE rolname=current_user`
