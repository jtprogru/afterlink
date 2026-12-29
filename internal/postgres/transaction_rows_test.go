package postgres

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

type scriptRows struct {
	pgx.Rows
	data   [][]any
	index  int
	err    error
	closed bool
}

func (tx *scriptTx) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	step := tx.s.next("query", sql, args...)
	rows := &scriptRows{data: step.rows, err: step.err}
	tx.s.t.Cleanup(func() {
		if !rows.closed {
			tx.s.t.Errorf("не закрыты строки %s", step.contains)
		}
	})
	return rows, nil
}

func (r *scriptRows) Close()     { r.closed = true }
func (r *scriptRows) Err() error { return r.err }
func (r *scriptRows) Next() bool {
	r.index++
	return !r.closed && r.index <= len(r.data)
}
func (r *scriptRows) Scan(dest ...any) error        { return (pgStep{row: r.data[r.index-1]}).Scan(dest...) }
func (r *scriptRows) CommandTag() pgconn.CommandTag { return pgconn.CommandTag{} }
func (r *scriptRows) RawValues() [][]byte           { return make([][]byte, len(r.data[r.index-1])) }

func checkBindingStep() pgStep {
	return pgStep{call: "conn.row", contains: "public.library_meta", args: []any{"test", SchemaVersion}, row: []any{true}}
}

func readScript(t *testing.T, steps ...pgStep) *Library {
	begin := pgStep{call: "begin", args: []any{pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}}}
	return scripted(t, append([]pgStep{checkBindingStep(), readMarker(), begin}, steps...)...)
}

func TestCatalogLibrarySnapshot(t *testing.T) {
	id := source.ArticleID("article")
	sub := store.LibrarySubscription{ID: 8, Name: "Раздел"}
	subs := pgStep{call: "query", contains: "public.subscription_labels", rows: [][]any{{sub.ID, sub.Name}}}
	articles := pgStep{call: "query", contains: "ORDER BY a.seq DESC", rows: [][]any{{id, int64(11), "habr.com", "manual", "https://habr.com/ru/articles/42/", []store.LibrarySubscription{sub}, source.Metadata{Title: "Статья"}, (*string)(nil), (*string)(nil), true, false, int64(3), int64(4), false, true, "", "", false}}}
	catalog, err := readScript(t, subs, articles, commit(nil)).Library(t.Context())
	if err != nil || len(catalog.Subscriptions) != 1 || catalog.Subscriptions[0] != sub || len(catalog.Articles) != 1 {
		t.Fatal(catalog, err)
	}
	a := catalog.Articles[0]
	if a.ID != id || a.Status != "saved" || !a.Manual || !a.Unavailable || a.HasError || a.Title != "Статья" || len(a.Subscriptions) != 1 || a.Subscriptions[0] != sub {
		t.Fatal(a)
	}
	articles.err = errors.New("чтение прервано")
	if _, err := readScript(t, subs, articles, rollback()).Library(t.Context()); !errors.Is(err, articles.err) {
		t.Fatal(err)
	}
}

func candidate(id string, seq int64, status string, failed int64) []any {
	return []any{source.ArticleID(id), seq, "habr.com", int64(0), false, status, failed != 0, failed, "Заголовок"}
}

func candidates(after int64, rows ...[]any) pgStep {
	return pgStep{call: "query", contains: "a.seq>$1", args: []any{after}, rows: rows}
}

func TestBatchCandidatesLimitedCursor(t *testing.T) {
	rows := &scriptRows{data: [][]any{
		candidate("a", 2, "check", 0), candidate("b", 3, "waiting", 0),
		candidate("c", 4, "waiting", 0), candidate("d", 5, "check", 0),
	}}
	p, err := store.BatchCandidates(rows, 1, 1)
	if err != nil || p.Cursor != 3 || len(p.Waiting) != 1 || p.Waiting[0].ArticleID != "b" || p.Check != 2 {
		t.Fatal(p, err)
	}
}

func TestProcessingHistoryEstimateAndLimits(t *testing.T) {
	start, end := time.UnixMilli(1000), time.UnixMilli(5000)
	job := []any{int64(1), "manual", "active", int64(0), int64(7), "failed", "process", int64(1), int64(0), start, &end, "download", "", "", int64(5000), "http", source.ArticleID("a"), int64(1), "Статья"}
	l := readScript(t,
		candidates(0, candidate("a", 1, "waiting", 7), candidate("b", 2, "waiting", 0), candidate("c", 3, "waiting", 0)),
		pgStep{call: "query", contains: "public.jobs", rows: [][]any{job}},
		pgStep{call: "query", contains: "public.http_limits", args: []any{int64(100000), false}, rows: [][]any{{"bad/path", "rate_limit", int64(104000)}, {"habr.com", "rate_limit", int64(103001)}}},
		pgStep{call: "row", contains: "public.schedules", err: pgx.ErrNoRows},
		pgStep{call: "query", contains: "public.timer_runs"}, commit(nil))
	p, err := l.Processing(t.Context(), 0, 100000)
	if err != nil || p.EstimateSeconds != 8 || len(p.History) != 1 || p.History[0].Failed != 1 || len(p.Limits) != 1 || p.Limits[0].Key != "habr.com" || p.Limits[0].Remaining != 4 {
		t.Fatal(p, err)
	}
}

func TestBatchRetryExactFailures(t *testing.T) {
	rows := candidates(0, candidate("a", 1, "waiting", 7), candidate("b", 2, "waiting", 9))
	l := writeScript(t, rows, rollback())
	if id, err := l.RetryBatch(t.Context(), map[source.ArticleID]int64{"a": 6}, 20); id != 0 || !errors.Is(err, store.ErrConflict) {
		t.Fatal(id, err)
	}
	for _, tc := range []struct {
		tag  string
		want error
	}{{"INSERT 0 2", nil}, {"INSERT 0 1", store.ErrConflict}} {
		end := commit(nil)
		if tc.want != nil {
			end = rollback()
		}
		l := writeScript(t, rows,
			pgStep{call: "row", contains: "INSERT INTO public.batches", args: []any{"retry", int64(20)}, row: []any{int64(5)}},
			pgStep{call: "exec", contains: "INSERT INTO public.jobs", args: []any{int64(5), []string{"a", "b"}, []int64{7, 9}}, tag: tc.tag}, end)
		id, err := l.RetryBatch(t.Context(), map[source.ArticleID]int64{"b": 9, "a": 7}, 20)
		if !errors.Is(err, tc.want) || err == nil && id != 5 || err != nil && id != 0 {
			t.Fatal(id, err)
		}
	}
}

func TestScheduleCatchupAndSkippedCursor(t *testing.T) {
	failure := errors.New("отказ фиксации партии")
	for _, commitErr := range []error{nil, failure} {
		l := writeScript(t,
			pgStep{call: "row", contains: "public.schedules", row: []any{int64(9), int64(1), "UTC", int64(1), int64(1), int64(1), int64(60000)}},
			pgStep{call: "row", contains: "public.batches", row: []any{false}},
			candidates(1, candidate("a", 2, "check", 0), candidate("b", 3, "waiting", 0), candidate("c", 4, "waiting", 0), candidate("d", 5, "check", 0)),
			pgStep{call: "row", contains: "INSERT INTO public.batches", args: []any{"timer", int64(181000)}, row: []any{int64(8)}},
			pgStep{call: "exec", contains: "INSERT INTO public.jobs", args: []any{int64(8), []string{"b"}, []int64{0}}, tag: "INSERT 0 1"},
			pgStep{call: "exec", contains: "INSERT INTO public.timer_runs", args: []any{int64(9), int64(180000), int64(181000), "catchup", int64(8), int64(3), int64(3)}},
			pgStep{call: "exec", contains: "UPDATE public.schedules", args: []any{int64(3), int64(240000), int64(9)}}, commit(commitErr))
		reason, err := l.Tick(t.Context(), 181000)
		if !errors.Is(err, commitErr) || err == nil && reason != "catchup" || err != nil && reason != "" {
			t.Fatal(reason, err)
		}
	}
}

func TestAcceptFeedRollbackSummary(t *testing.T) {
	f := store.FeedLease{ID: 5, Revision: 2, Token: "token", Direct: true, Host: "news.example", URL: "https://news.example/rss", URLDigest: "digest", Interval: 300000}
	issue := store.FeedIssue{Format: "RSS", Read: 1}
	failure := errors.New("не записана сводка")
	for _, failCommit := range []bool{false, true} {
		update := pgStep{call: "exec", contains: "UPDATE public.feeds", tag: "UPDATE 1", args: []any{f.ID, f.Revision, f.Token, int64(5), "RSS", "", "", int64(300005), issue.Summary().String(), false}}
		end := commit(failure)
		if !failCommit {
			update.err, end = failure, rollback()
		}
		l := writeScript(t,
			pgStep{call: "row", contains: "public.feeds", args: []any{f.ID, f.Revision, f.Token, int64(5), f.URL, f.URLDigest, f.Host, 1, f.Interval}, row: []any{true}},
			pgStep{call: "query", contains: "public.subscriptions", args: []any{f.ID}, rows: [][]any{{int64(17), int64(0), false, true, "", ""}}}, update, end)
		summary, next, err := l.AcceptFeed(t.Context(), f, func() time.Time { return time.UnixMilli(5) }, issue)
		if !errors.Is(err, failure) || summary != (store.FeedSummary{}) || next != 0 {
			t.Fatal(summary, next, err)
		}
	}
}
