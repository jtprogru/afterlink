package postgres

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jtprogru/afterlink/internal/archive"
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

func (l *Library) BackupState(ctx context.Context) (id string, snapshots, unfinished int, err error) {
	if err = l.checkBinding(ctx); err != nil {
		return
	}
	err = l.conn.QueryRow(ctx, `SELECT (SELECT count(*) FROM public.snapshots),(SELECT count(*) FROM public.jobs WHERE finished_at IS NULL)`).Scan(&snapshots, &unfinished)
	return l.id, snapshots, unfinished, err
}

// RestoreCold открывает только сверенный архив. Неудача пересборки поиска
// не должна лишать владельца доступа к восстановленным оригиналам.
func RestoreCold(ctx context.Context, conn *pgx.Conn, target Objects, id string, objects []store.Artifact, files archive.BlobReader, verify func(*Library) error) (opened time.Time, err error) {
	if empty, e := target.Empty(ctx); e != nil || !empty || verify == nil {
		return time.Time{}, store.ErrConflict
	}
	err = pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE public.library_meta SET ready=false WHERE ready AND instance_id=$1 AND schema_version=$2
   AND NOT EXISTS(SELECT FROM public.search_documents) AND NOT EXISTS(SELECT FROM public.search_parts)`, id, SchemaVersion)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrBinding
		}
		// Незавершённой ручной загрузке для Reclaim нужна истёкшая аренда, а не NULL.
		_, err = tx.Exec(ctx, `UPDATE public.jobs SET lease_until=clock_timestamp(),token=gen_random_uuid()::text WHERE finished_at IS NULL AND token IS NOT NULL;
   UPDATE public.outbox SET lease_until=NULL,token=NULL WHERE delivered_at IS NULL;
   UPDATE public.feeds SET lease_token=NULL,lease_until=NULL WHERE lease_token IS NOT NULL`)
		return err
	})
	if err != nil {
		return
	}
	if err = RestoreArchive(ctx, conn, target, id, objects, files); err != nil {
		return
	}
	l := Library{conn: conn, objects: target, id: id}
	if err = l.complete(ctx, verify); err != nil {
		return
	}
	if _, err = Open(ctx, conn, target); err != nil {
		return
	}
	opened = time.Now()
	return opened, l.restoreIndex(ctx)
}

// Не меняем доставку, попытки и сроки outbox ради восстановления производных данных.
func (l *Library) restoreIndex(ctx context.Context) error {
	docs, err := l.indexDocuments(ctx, "")
	if err != nil {
		return err
	}
	var first error
	for _, e := range docs {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := l.applyIndex(ctx, e, false); err != nil && first == nil {
			first = err
		}
	}
	if first != nil {
		return first
	}
	counts, err := l.indexCounts(ctx)
	if err == nil && counts.markdown != counts.indexed {
		return store.ErrConflict
	}
	return err
}
