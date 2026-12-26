//go:build slice && pgcorpus

package postgres

import (
	"net/url"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/jtprogru/afterlink/internal/search"
)

// Только на паре из TestSearchReindex, включая обновлённое там название.
func TestGINMaintenance(t *testing.T) {
	ctx := t.Context()
	l, _ := corpusLibrary(t)
	before, err := l.indexCounts(ctx)
	if err != nil || os.Getenv("AFTERLINK_CORPUS_ID") != l.id || before.markdown != archiveCorpusSize || before.indexed != before.markdown || before.pending != 0 {
		t.Fatal("ожидалась отдельная установка make storage-search", err)
	}
	find := func(q string, hits int) search.Results {
		t.Helper()
		r, err := l.Find(ctx, url.Values{"q": {q}, "size": {"10"}})
		corpusCheck(t, err)
		if r.Skipped || r.Incomplete || r.Changed || len(r.Hits) != hits {
			t.Fatalf("%q: hits=%d skipped=%t incomplete=%t changed=%t", q, len(r.Hits), r.Skipped, r.Incomplete, r.Changed)
		}
		return r
	}
	updated := find("Тестпереиндексации", 1)
	page := find("Документ C#", 10)

	// Разность позиций WAL включает и фоновую запись всего кластера.
	sample := func() (gin, wal int64) {
		t.Helper()
		corpusCheck(t, l.conn.QueryRow(ctx, `SELECT pg_relation_size('public.search_terms'),
			pg_wal_lsn_diff(pg_current_wal_insert_lsn(),'0/0')::bigint`).Scan(&gin, &wal))
		return gin, wal
	}
	gin, wal := sample()
	report := func(phase string, start time.Time) {
		elapsed := time.Since(start)
		nextGin, nextWAL := sample()
		t.Logf("phase=%s elapsed=%s gin_before_bytes=%d gin_after_bytes=%d cluster_wal_bytes=%d", phase, elapsed, gin, nextGin, nextWAL-wal)
		gin, wal = nextGin, nextWAL
	}
	clean := func(phase string) {
		t.Helper()
		var pages int64
		start := time.Now()
		corpusCheck(t, l.conn.QueryRow(ctx, `SELECT gin_clean_pending_list('public.search_terms')`).Scan(&pages))
		report(phase, start)
		t.Logf("phase=%s cleaned_pages=%d", phase, pages)
	}
	clean("after_reindex")
	// Атомарно возвращаем те же части названий. UPDATE terms=terms допускает HOT без записи в GIN.
	start := time.Now()
	tag, err := l.conn.Exec(ctx, `WITH titles AS (
		DELETE FROM public.search_parts WHERE block_no=0 RETURNING article_id,block_no,part_no,terms)
		INSERT INTO public.search_parts(article_id,block_no,part_no,terms)
		SELECT article_id,block_no,part_no,terms FROM titles ORDER BY article_id,part_no`)
	corpusCheck(t, err)
	report("rewrite_titles", start)
	if tag.RowsAffected() != archiveCorpusSize {
		t.Fatalf("перезаписано частей названий: %d", tag.RowsAffected())
	}
	clean("gin_clean_pending_list")
	start = time.Now()
	_, err = l.conn.Exec(ctx, `VACUUM (ANALYZE) public.search_parts`)
	corpusCheck(t, err)
	report("vacuum_analyze", start)

	after, err := l.indexCounts(ctx)
	corpusCheck(t, err)
	if before != after {
		t.Fatalf("изменился статус индекса: %+v → %+v", before, after)
	}
	if !reflect.DeepEqual(updated, find("Тестпереиндексации", 1)) || !reflect.DeepEqual(page, find("Документ C#", 10)) {
		t.Fatal("изменилась выдача после обслуживания GIN")
	}
}
