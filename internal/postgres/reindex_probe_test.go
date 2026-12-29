//go:build slice && pgcorpus

package postgres

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// В RebuildIndex первый UPDATE идёт сразу после захвата library_meta в write,
// второй — после переноса и проверки всех частей, ещё до COMMIT и DROP TEMP.
type reindexTrace struct {
	afterLock, beforeCommit func()
}

func (r *reindexTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, q pgx.TraceQueryStartData) context.Context {
	switch {
	case r.afterLock != nil && strings.HasPrefix(q.SQL, "UPDATE public.outbox o SET delivered_at="):
		r.afterLock()
		r.afterLock = nil
	case r.beforeCommit != nil && strings.HasPrefix(q.SQL, "UPDATE public.library_meta SET search_generation="):
		r.beforeCommit()
		r.beforeCommit = nil
	}
	return ctx
}

func (*reindexTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

const searchIndexBytes = `pg_total_relation_size('public.search_documents')+pg_total_relation_size('public.search_parts')`

func (r *reindexTrace) measure(t *testing.T, phase string, l *Library, reads *int, observer, writer *pgx.Conn) {
	t.Helper()
	ctx := t.Context()
	var wal string
	var before int64
	corpusCheck(t, observer.QueryRow(ctx, `SELECT pg_current_wal_insert_lsn()::text, `+searchIndexBytes).Scan(&wal, &before))

	builderPID, writerPID := int32(l.sliceConn().PgConn().PID()), int32(writer.PgConn().PID())
	var wg sync.WaitGroup
	t.Cleanup(wg.Wait) // И при Fatal внутри RebuildIndex дождаться писателя до закрытия соединения.
	var waiting, acquired time.Time
	var writerErr, sampleErr error
	r.afterLock = func() {
		wg.Go(func() {
			deadline, cancel := context.WithTimeout(ctx, time.Minute)
			defer cancel()
			// Часы сервера после получения той же строки, не до узла LockRows.
			writerErr = writer.QueryRow(deadline, `WITH locked AS MATERIALIZED (
				SELECT FROM public.library_meta WHERE singleton FOR UPDATE)
				SELECT clock_timestamp() FROM locked`).Scan(&acquired)
		})
	}
	var tempDocs, tempParts, mvcc int64
	var sample time.Duration
	r.beforeCommit = func() {
		start := time.Now()
		deadline, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		// Один запрос наблюдателя под блокировкой. OID временных таблиц — из блокировок сборщика.
		sampleErr = observer.QueryRow(deadline, `WITH staging AS (
			SELECT oid,relname FROM pg_class WHERE relpersistence='t' AND oid IN (
				SELECT relation FROM pg_locks WHERE pid=$1 AND granted AND locktype='relation'))
			SELECT waitstart,
				(SELECT pg_total_relation_size(oid) FROM staging WHERE relname='rebuild_documents'),
				(SELECT pg_total_relation_size(oid) FROM staging WHERE relname='rebuild_parts'), `+searchIndexBytes+`
			FROM pg_locks WHERE pid=$2 AND NOT granted AND waitstart IS NOT NULL
				AND $1=ANY(pg_blocking_pids($2))`, pgx.QueryExecModeExec, builderPID, writerPID).
			Scan(&waiting, &tempDocs, &tempParts, &mvcc)
		sample = time.Since(start)
	}
	start := time.Now()
	old := *reads
	n, err := l.RebuildIndex(ctx)
	elapsed := time.Since(start)
	wg.Wait()
	if err != nil || n != archiveCorpusSize || *reads-old != n {
		t.Fatal("восстановление индекса", n, *reads-old, err)
	}
	if r.afterLock != nil || r.beforeCommit != nil {
		t.Fatalf("phase=%s: не найдены границы финальной замены в RebuildIndex", phase)
	}
	corpusCheck(t, writerErr)
	if sampleErr != nil || waiting.IsZero() || !acquired.After(waiting) || tempDocs <= 0 || tempParts <= 0 || mvcc <= 0 {
		t.Fatalf("phase=%s: писатель %d, сборщик %d, ожидание %v → %v, TEMP=%d+%d MVCC=%d: %v",
			phase, writerPID, builderPID, waiting, acquired, tempDocs, tempParts, mvcc, sampleErr)
	}
	var walBytes, after int64
	corpusCheck(t, observer.QueryRow(ctx, `SELECT pg_wal_lsn_diff(pg_current_wal_insert_lsn(),$1::text::pg_lsn)::bigint, `+searchIndexBytes, wal).Scan(&walBytes, &after))
	t.Logf("phase=%s rebuild=%s md_get=%d cluster_wal_bytes=%d writer_wait=%s sample_under_lock=%s", phase, elapsed, n, walBytes, acquired.Sub(waiting), sample)
	// При удержании всего WAL фазы, без повторного учёта старого индекса. Не пик файловой системы.
	estimate := tempDocs + tempParts + mvcc + walBytes
	t.Logf("phase=%s index_before_bytes=%d temp_documents_bytes=%d temp_parts_bytes=%d mvcc_index_bytes=%d index_bytes=%d disk_estimate_bytes=%d extra_estimate_bytes=%d",
		phase, before, tempDocs, tempParts, mvcc, after, estimate, estimate-before)
}
