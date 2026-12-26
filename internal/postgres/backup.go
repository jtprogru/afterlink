package postgres

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/jtprogru/afterlink/internal/store"
)

// Сеансовая блокировка не держит транзакцию во время обхода RustFS.
const backupLock = `hashtextextended('afterlink:offline',0)`

// LockOffline требует остановить остальные процессы. Соединение закрывает вызывающий.
func LockOffline(ctx context.Context, conn *pgx.Conn) error {
	var locked bool
	err := conn.QueryRow(ctx, `SELECT NOT EXISTS(SELECT FROM pg_stat_activity WHERE datname=current_database()
  AND pid<>pg_backend_pid() AND backend_type='client backend') AND pg_try_advisory_lock(`+backupLock+`)`).Scan(&locked)
	if err == nil && !locked {
		return store.ErrConflict
	}
	return err
}
