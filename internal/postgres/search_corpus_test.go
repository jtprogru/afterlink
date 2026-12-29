//go:build slice && pgcorpus

package postgres

import (
	"context"
	"net/url"
	"os"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jtprogru/afterlink/internal/search"
	"github.com/jtprogru/afterlink/internal/testcorpus"
	"golang.org/x/sys/unix"
)

const archiveCorpusSize = 5000

func corpusUsage(t *testing.T) {
	var u unix.Rusage
	corpusCheck(t, unix.Getrusage(unix.RUSAGE_SELF, &u))
	rss := int64(u.Maxrss)
	if runtime.GOOS == "linux" {
		rss *= 1024
	}
	t.Logf("go_peak_rss_bytes=%d go_cpu=%s", rss, time.Duration(u.Utime.Nano()+u.Stime.Nano()))
}

// В отличие от storage-corpus, здесь все дескрипторы указывают на реальные объекты.
func TestSearchLoad(t *testing.T) {
	t.Cleanup(func() { corpusUsage(t) })
	ctx := t.Context()
	conn := connectSlice(t, ctx)
	bucket := sliceBucket(t, "afterlink-slice")
	corpusCheck(t, Init(ctx, conn, bucket))
	var environment string
	corpusCheck(t, conn.QueryRow(ctx, `SELECT concat_ws(' / ', version(), current_setting('server_encoding'), datctype, datcollate) FROM pg_database WHERE datname=current_database()`).Scan(&environment))
	t.Log(environment)
	docs := corpusDocuments(t, archiveCorpusSize)
	start := time.Now()
	const writers = 6
	var wg sync.WaitGroup
	errs := make([]error, writers)
	for w := range writers {
		wg.Go(func() {
			for i := w; i < len(docs); i += writers {
				d := docs[i]
				if err := bucket.PutIfAbsent(ctx, d.key("html"), []byte(d.html())); err != nil {
					errs[w] = err
					return
				}
				if err := bucket.PutIfAbsent(ctx, d.key("md"), []byte(d.md)); err != nil {
					errs[w] = err
					return
				}
			}
		})
	}
	wg.Wait()
	for _, err := range errs {
		corpusCheck(t, err)
	}
	t.Logf("PUT=%d elapsed=%s", 2*len(docs), time.Since(start))
	tx, err := conn.Begin(ctx)
	corpusCheck(t, err)
	loadCorpus(t, tx, docs)
	corpusCheck(t, tx.Commit(ctx))
	var size int64
	corpusCheck(t, conn.QueryRow(ctx, `SELECT sum(size) FROM public.artifacts`).Scan(&size))
	t.Logf("archive_bytes=%d", size)
}

func corpusLibrary(t *testing.T) (*Library, *int) {
	t.Helper()
	return openCorpusLibrary(t, connectSlice(t, t.Context()))
}

func openCorpusLibrary(t *testing.T, conn *pgx.Conn) (*Library, *int) {
	t.Helper()
	t.Cleanup(func() { corpusUsage(t) })
	l, err := Open(t.Context(), conn, sliceBucket(t, "afterlink-slice"))
	corpusCheck(t, err)
	reads := 0
	l.objects = duringRead{l.objects, func() {
		if l.sliceConn().PgConn().TxStatus() != 'I' || l.sliceConn().PgConn().IsBusy() {
			t.Fatal("GET при открытой SQL-транзакции или запросе")
		}
		reads++
	}}
	return l, &reads
}

func TestSearchPages(t *testing.T) {
	ctx := t.Context()
	l, reads := corpusLibrary(t)
	docs := corpusDocuments(t, archiveCorpusSize)
	explain := func(name, sql string, args ...any) {
		t.Helper()
		rows, err := l.conn.Query(ctx, "EXPLAIN (ANALYZE, BUFFERS) "+sql, args...)
		corpusCheck(t, err)
		plan, err := pgx.CollectRows(rows, pgx.RowTo[string])
		corpusCheck(t, err)
		t.Logf("%s:\n%s", name, strings.Join(plan, "\n"))
	}
	explain("coverage", searchCoverageSQL)
	batch := make([]int64, 64)
	for i := range batch {
		batch[i] = int64(i + 1)
	}
	explain("projection", webProjectionSQL, batch)
	var coverage, base []time.Duration
	for range 10 {
		start := time.Now()
		c, err := l.searchCoverage(ctx)
		corpusCheck(t, err)
		if c.Total != len(docs) || c.Documents != len(docs) {
			t.Fatal(c)
		}
		coverage = append(coverage, time.Since(start))
	}
	for _, raw := range []string{"C++", "SIGTERM"} {
		terms, err := search.CandidateTerms(raw)
		corpusCheck(t, err)
		explain(raw, webCandidatesSQL, terms, "", "", "", "", 4097, "")
	}
	var pages, hits, gets, fragments int
	for i, raw := range corpusQueries() {
		v := url.Values{"q": {raw}, "size": {"50"}}
		var ref search.Results
		q, err := search.ParseQuery(v, &ref)
		corpusCheck(t, err)
		want := make(map[int64]search.Hit)
		for _, d := range docs {
			h, ok, err := q.VerifyEvidence(ctx, d.SearchDocument, d.md)
			corpusCheck(t, err)
			if ok {
				want[h.Seq] = h
			}
		}
		for page := 1; ; page++ {
			v.Set("page", strconv.Itoa(page))
			before := *reads
			start := time.Now()
			r, err := l.Find(ctx, v)
			elapsed := time.Since(start)
			corpusCheck(t, err)
			if r.Skipped || r.Incomplete || r.Changed || len(r.Hits) != min(r.Size, len(want)) || r.More != (len(want) > r.Size) {
				t.Fatalf("%.20q page=%d hits=%d remaining=%d skipped=%t incomplete=%t changed=%t more=%t", raw, page, len(r.Hits), len(want), r.Skipped, r.Incomplete, r.Changed, r.More)
			}
			for _, hit := range r.Hits {
				if !reflect.DeepEqual(hit, want[hit.Seq]) {
					t.Fatalf("%.20q: повтор или неверная цитата seq=%d", raw, hit.Seq)
				}
				delete(want, hit.Seq)
			}
			checked := *reads - before
			if checked != len(r.Hits) {
				t.Fatalf("%.20q: GET=%d hits=%d more=%t", raw, checked, len(r.Hits), r.More)
			}
			for _, hit := range r.Hits {
				if hit.BlockNo == 0 {
					continue
				}
				startReads := *reads
				e, err := l.Fragment(ctx, hit.ID, hit.SnapshotID, hit.BlockNo, search.MapVersion)
				if err != nil || e.ID != hit.ID || e.SnapshotID != hit.SnapshotID || e.Section != hit.Section || e.Text == "" || !strings.Contains(docs[hit.Seq-1].md, e.Text) || *reads-startReads != 1 {
					t.Fatalf("%.20q: фрагмент seq=%d block=%d: %v", raw, hit.Seq, hit.BlockNo, err)
				}
				fragments++
				break
			}
			gets += checked
			hits += len(r.Hits)
			pages++
			if i < len(testcorpus.Cases) {
				base = append(base, elapsed)
			}
			if page == 1 || !r.More {
				t.Logf("q=%.20q page=%d elapsed=%s hits=%d md_get=%d", raw, page, elapsed, len(r.Hits), checked)
			}
			if !r.More {
				break
			}
			v.Set("generation", r.Generation)
		}
	}
	for name, times := range map[string][]time.Duration{"coverage": coverage, "base": base} {
		slices.Sort(times)
		t.Logf("%s n=%d p50=%s p95=%s", name, len(times), times[(len(times)-1)/2], times[(95*len(times)-1)/100])
	}
	t.Logf("queries=%d pages=%d hits=%d md_get=%d fragment_get=%d incomplete=0", len(corpusQueries()), pages, hits, gets, fragments)
	before := *reads
	start := time.Now()
	r, err := l.Find(ctx, url.Values{"q": {"Обычный-текст"}})
	if err != nil || !r.Incomplete || r.More || len(r.Hits) != 0 || *reads != before {
		t.Fatal("4096 ложных кандидатов", err)
	}
	t.Logf("budget=4096 incomplete=true md_get=0 elapsed=%s", time.Since(start))
}

// Только на паре из TestSearchLoad, заново открытой после перезапуска обеих служб.
func TestSearchReindex(t *testing.T) {
	ctx := t.Context()
	observer := connectSlice(t, ctx)
	writer := connectSlice(t, ctx)
	var trace reindexTrace
	cfg := observer.Config()
	cfg.Tracer = &trace
	conn, err := pgx.ConnectConfig(ctx, cfg)
	corpusCheck(t, err)
	t.Cleanup(func() { corpusCheck(t, conn.Close(context.Background())) })
	l, reads := openCorpusLibrary(t, conn)
	c, err := l.indexCounts(ctx)
	if err != nil || os.Getenv("AFTERLINK_CORPUS_ID") != l.id || c.markdown != archiveCorpusSize || c.indexed != c.markdown || c.pending != 0 {
		t.Fatal("ожидалась отдельная установка make storage-search", err)
	}
	v := url.Values{"q": {"C#"}, "size": {"10"}}
	before, err := l.Find(ctx, v)
	if err != nil || len(before.Hits) != 10 {
		t.Fatal("поиск после перезапуска", err)
	}
	_, err = l.conn.Exec(ctx, `TRUNCATE public.search_parts,public.search_documents`)
	corpusCheck(t, err)
	if empty, err := l.Find(ctx, v); err != nil || len(empty.Hits) != 0 || empty.Report.Changed != archiveCorpusSize {
		t.Fatal("отсутствие индекса", err)
	}
	after := before
	for _, phase := range []string{"empty", "live"} {
		trace.measure(t, phase, l, reads, observer, writer)
		after, err = l.Find(ctx, v)
		if err != nil || before.Generation == after.Generation {
			t.Fatal("поколение не изменилось", err)
		}
		before.Generation = after.Generation
		if !reflect.DeepEqual(before, after) {
			t.Fatal("изменился порядок после пересборки", err)
		}
	}
	tx, err := writer.Begin(ctx)
	corpusCheck(t, err)
	_, err = tx.Exec(ctx, `SELECT FROM public.library_meta FOR UPDATE`)
	corpusCheck(t, err)
	deadline, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	locked, err := l.Find(deadline, v)
	corpusCheck(t, tx.Rollback(ctx))
	if err != nil || !reflect.DeepEqual(locked, after) {
		t.Fatal("чтение при занятом писателе", err)
	}
	hit := after.Hits[0]
	corpusCheck(t, l.UpdateMetadata(ctx, hit.ID, 1, "Тестпереиндексации", hit.Author))
	if pending, err := l.Find(ctx, v); err != nil || pending.Report.Changed != 1 || pending.Generation == before.Generation {
		t.Fatal("отставание", err)
	}
	start := time.Now()
	if n, err := l.UpdateIndex(ctx); err != nil || n != 1 {
		t.Fatal("обновление", n, err)
	}
	t.Logf("update=%s", time.Since(start))
	v.Set("generation", after.Generation)
	if stale, err := l.Find(ctx, v); err != nil || !stale.Changed || len(stale.Hits) > 0 {
		t.Fatal("устаревшая выдача", err)
	}
	result, err := l.Find(ctx, url.Values{"q": {"Тестпереиндексации"}})
	if err != nil || len(result.Hits) != 1 || result.Hits[0].ID != hit.ID {
		t.Fatalf("не обновлена статья №%d: %v", hit.Seq, err)
	}
}
