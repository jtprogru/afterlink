// Отдельный инструмент для холодной копии. Рабочий сервер не запускает pg_dump или pg_restore.
package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/jackc/pgx/v5"
	"github.com/jtprogru/afterlink/internal/backup"
	"github.com/jtprogru/afterlink/internal/pgconfig"
	"github.com/jtprogru/afterlink/internal/postgres"
)

var version = "dev"

const usage = `afterlink-backup create|restore --dir /путь/к/комплекту --offline
afterlink-backup verify --dir /путь/к/комплекту
afterlink-backup verify-legacy --dir /путь/к/комплекту
afterlink-backup upgrade --dir /путь/к/комплекту --offline
verify и restore требуют схему 12. verify-legacy проверяет копию схемы 10 или 11, upgrade переносит её в схему 12.
--offline подтверждает, что все процессы записи остановлены. Восстанавливайте только собственный доверенный комплект в новую пустую пару.`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

type operations struct {
	capture          func(context.Context, string, string, *pgx.ConnConfig, postgres.Objects) (backup.Manifest, error)
	restore, upgrade func(context.Context, string, *pgx.ConnConfig, postgres.Objects) (backup.Manifest, backup.Timing, error)
}

func run(ctx context.Context, args []string, out, diag io.Writer) int {
	return operations{capture: backup.Capture, restore: backup.Restore, upgrade: backup.Upgrade}.run(ctx, args, out, diag)
}

func (ops operations) run(ctx context.Context, args []string, out, diag io.Writer) int {
	if len(args) == 1 && args[0] == "--help" {
		_, _ = fmt.Fprintln(out, usage)
		return 0
	}
	verify := len(args) == 3 && (args[0] == "verify" || args[0] == "verify-legacy")
	offline := len(args) == 4 && (args[0] == "create" || args[0] == "restore" || args[0] == "upgrade") && args[3] == "--offline"
	if !verify && !offline || args[1] != "--dir" || !filepath.IsAbs(args[2]) || filepath.Clean(args[2]) != args[2] || args[2] == "/" {
		_, _ = fmt.Fprintln(diag, usage)
		return 2
	}
	action, dir := args[0], args[2]
	var m backup.Manifest
	var err error
	if verify {
		check := backup.Verify
		if action == "verify-legacy" {
			check = backup.VerifyLegacy
		}
		m, err = check(ctx, dir)
		if err != nil {
			_, _ = fmt.Fprintln(diag, "Комплект не прошёл проверку. Проверьте версию схемы, путь, права и целостность файлов.")
			return 1
		}
	}
	var report string
	if offline {
		cfg, objects, e := pgconfig.Config("afterlink", action == "restore" || action == "upgrade")
		if e != nil {
			_, _ = fmt.Fprintln(diag, pgconfig.ErrSettings)
			return 1
		}
		if action == "create" {
			m, err = ops.capture(ctx, dir, version, cfg, objects)
		} else {
			restore := ops.restore
			if action == "upgrade" {
				restore = ops.upgrade
				report = fmt.Sprintf(" target_schema=%d", postgres.SchemaVersion)
			}
			var timing backup.Timing
			m, timing, err = restore(ctx, dir, cfg, objects)
			report += fmt.Sprintf(" archive=%s index=%s", timing.Archive, timing.Index)
			if err != nil && timing.Archive > 0 {
				_, _ = fmt.Fprintln(diag, "Ошибка: архив восстановлен, поиск неполный. Проверьте search status и повторите search rebuild после устранения причины."+report)
				return 1
			}
		}
		if err != nil {
			// Не выводить сообщения libpq, пути и содержимое дампа.
			_, _ = fmt.Fprintln(diag, backup.Diagnostic(err))
			return 1
		}
	}
	if _, err := fmt.Fprintf(out, "%s: schema=%d snapshots=%d unfinished=%d objects=%d bytes=%d reserved=%d%s\n", action, m.Schema, m.Snapshots, m.Unfinished, m.Stats.Objects, m.Stats.Bytes, m.Stats.NotUploaded, report); err != nil {
		return 1
	}
	return 0
}
