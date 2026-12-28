// Command preview serves the disposable storage fixture strictly read-only.
package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"syscall"

	"github.com/jackc/pgx/v5"
	"github.com/jtprogru/afterlink/internal/pgconfig"
	"github.com/jtprogru/afterlink/internal/postgres"
	"github.com/jtprogru/afterlink/internal/web"
	"github.com/jtprogru/afterlink/tests/storage/internal/fixture"
)

func run(ctx context.Context) error {
	cfg, bucket, err := pgconfig.Config("afterlink_reader", false)
	if err != nil {
		return err
	}
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return postgres.ErrDatabase
	}
	defer func() { _ = conn.Close(context.Background()) }()
	var restricted bool
	err = conn.QueryRow(ctx, `SELECT NOT rolsuper AND NOT rolcreatedb AND NOT rolcreaterole
		AND current_setting('transaction_read_only')='on'
		AND NOT has_schema_privilege('public','CREATE')
		AND NOT has_any_column_privilege('public.feeds','SELECT')
		AND NOT has_any_column_privilege('public.direct_feeds','SELECT')
		AND NOT has_any_column_privilege('public.subscriptions','SELECT')
		AND NOT has_any_column_privilege('public.sources','SELECT')
		AND NOT EXISTS (SELECT FROM pg_attribute WHERE attrelid='public.subscription_labels'::regclass AND attnum>0
			AND NOT attisdropped AND attname NOT IN ('subscription_id','feed_id','name','host')
			AND has_column_privilege(attrelid,attnum,'SELECT'))
		AND NOT has_column_privilege('public.jobs','token','SELECT')
		AND NOT has_column_privilege('public.outbox','token','SELECT')
		AND NOT EXISTS (SELECT FROM pg_class WHERE relnamespace='public'::regnamespace AND relkind IN ('r','p')
			AND (has_table_privilege(oid,'DELETE, TRUNCATE') OR has_any_column_privilege(oid,'INSERT, UPDATE')))
		FROM pg_roles WHERE rolname=current_user`).Scan(&restricted)
	if err != nil {
		return errors.New("не удалось проверить права пользователя PostgreSQL")
	}
	if !restricted {
		return errors.New("для просмотра нужна роль PostgreSQL только для чтения")
	}
	reader, err := postgres.Open(ctx, conn, bucket)
	if err != nil {
		return err
	}
	return fixture.Serve(ctx, func(host string) (http.Handler, error) { return web.NewReadOnly(reader, host) })
}

func main() {
	if len(os.Args) != 1 {
		fmt.Fprintln(os.Stderr, "выполните make storage-preview")
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx)
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
