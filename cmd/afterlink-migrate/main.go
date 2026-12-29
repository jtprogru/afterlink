// Command afterlink-migrate переносит остановленную копию SQLite в пустую пару PostgreSQL и RustFS.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/jackc/pgx/v5"
	"github.com/jtprogru/afterlink/internal/migrate"
	"github.com/jtprogru/afterlink/internal/pgconfig"
	"github.com/jtprogru/afterlink/internal/postgres"
	"github.com/jtprogru/afterlink/internal/rustfs"
)

const usage = `afterlink-migrate --from-dir /абсолютный/путь/к/копии [--dry-run | --compare=запрос ...]
--dry-run: проверить копию SQLite и пустоту PostgreSQL и RustFS без записи.
--compare: без записи сверить копию с готовым FTS5 и перенесённую библиотеку после остановки клиентов.
Для постоянной пары укажите AFTERLINK_INSTALLATION=compose.
Для переноса и --dry-run укажите доступное место в AFTERLINK_TARGET_BYTES.
Без AFTERLINK_INSTALLATION для afterlink_test доступен только --dry-run без проверки места.`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

func run(ctx context.Context, args []string, out, diag io.Writer) int {
	return runWith(ctx, args, out, diag, migrate.Prepare)
}

func runWith(ctx context.Context, args []string, out, diag io.Writer, prepare func(context.Context, string) (*migrate.Plan, error)) int {
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
		_, _ = fmt.Fprintln(out, usage)
		return 0
	}
	fs := flag.NewFlagSet("afterlink-migrate", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	dir := fs.String("from-dir", "", "")
	dry := fs.Bool("dry-run", false, "")
	var queries []string
	fs.Func("compare", "", func(q string) error {
		if strings.TrimSpace(q) == "" {
			return errors.New("пустой запрос")
		}
		queries = append(queries, q)
		return nil
	})
	// --compare можно повторять. Запрещаем дубли остальных флагов и --dry-run=false.
	flags := 0
	for _, arg := range args {
		if strings.HasPrefix(arg, "-") {
			flags++
		}
	}
	parseErr := fs.Parse(args)
	validMode := !*dry && flags == 1+len(queries) || *dry && len(queries) == 0 && flags == 2
	if parseErr != nil || fs.NArg() != 0 || !validMode || !filepath.IsAbs(*dir) || *dir == "/" || filepath.Clean(*dir) != *dir {
		_, _ = fmt.Fprintln(diag, usage)
		return 2
	}
	plan, err := prepare(ctx, *dir)
	if err != nil {
		_, _ = fmt.Fprintln(diag, err)
		return 1
	}
	message := "PostgreSQL и RustFS пусты. Данные не переносились."
	if len(queries) > 0 {
		message, err = compare(ctx, plan, queries)
	} else if *dry && os.Getenv("AFTERLINK_INSTALLATION") == "" && os.Getenv("PGDATABASE") == "afterlink_test" {
		err = checkTarget(ctx)
		message += " Свободное место на постоянном стенде не проверялось."
	} else {
		err = transfer(ctx, plan, *dry)
		if !*dry {
			message = "Перенос завершён. Архив и индекс проверены."
		}
	}
	if err != nil {
		_, _ = fmt.Fprintln(diag, err)
		return 1
	}
	if _, err := fmt.Fprintf(out, "%s\n%s\n", plan.Report(), message); err != nil {
		return 1
	}
	return 0
}

func compare(ctx context.Context, plan *migrate.Plan, queries []string) (string, error) {
	cfg, b, err := pgconfig.Config("afterlink_auditor", false)
	if err != nil {
		return "", pgconfig.ErrSettings
	}
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return "", postgres.ErrDatabase
	}
	defer func() { _ = conn.Close(context.Background()) }()
	hits, fragments, err := plan.Compare(ctx, conn, b, queries)
	if err != nil {
		return "", fmt.Errorf("сверка не пройдена: %w", err)
	}
	return fmt.Sprintf("Сверка без записи: queries=%d hits=%d fragments=%d", len(queries), hits, fragments), nil
}

func transfer(ctx context.Context, p *migrate.Plan, dry bool) error {
	cfg, b, err := pgconfig.Config("afterlink", !dry)
	if err != nil {
		return pgconfig.ErrSettings
	}
	available, err := strconv.ParseInt(os.Getenv("AFTERLINK_TARGET_BYTES"), 10, 64)
	if err != nil || available < p.RequiredBytes {
		return errors.New("не подтверждено достаточно свободного места для переноса")
	}
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return postgres.ErrDatabase
	}
	defer func() { _ = conn.Close(context.Background()) }()
	if dry {
		return postgres.CheckUnused(ctx, conn, b)
	}
	if err := p.Transfer(ctx, conn, b); err != nil {
		return errors.New("перенос не подтверждён; проверьте состояние цели, для повтора нужна новая пустая пара")
	}
	return nil
}

func checkTarget(ctx context.Context) error {
	endpoint, bucket := os.Getenv("AWS_ENDPOINT_URL_S3"), os.Getenv("S3_BUCKET")
	if endpoint != "http://127.0.0.1:19000" || bucket != "afterlink-test" || os.Getenv("AWS_REGION") != "us-east-1" {
		return errors.New("нужны клиентские настройки стенда из client.env")
	}
	blobs, err := rustfs.New(endpoint, bucket, os.Getenv("AWS_ACCESS_KEY_ID"), os.Getenv("AWS_SECRET_ACCESS_KEY"))
	if err != nil {
		return errors.New("проверьте настройки RustFS стенда")
	}
	if err := postgres.CheckEmpty(ctx); err != nil {
		return err
	}
	empty, err := blobs.Empty(ctx)
	if err != nil {
		return fmt.Errorf("RustFS: %w", err)
	}
	if !empty {
		return errors.New("целевой бакет RustFS не пуст")
	}
	return nil
}
