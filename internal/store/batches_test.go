//go:build slice && !pgapp

package store

import (
	"errors"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/jtprogru/afterlink/internal/source"
)

func batchDB(t *testing.T) *Store {
	t.Helper()
	dir := filepath.Join(physicalTemp(t), "library")
	if err := Init(t.Context(), dir); err != nil {
		t.Fatal(err)
	}
	s, err := Open(t.Context(), dir, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { rootOK(t, s.Close()) })
	return s
}

func batchArticles(t *testing.T, s *Store, keys ...int) []source.ArticleID {
	t.Helper()
	var ids []source.ArticleID
	for _, key := range keys {
		addr, err := source.Resolve(fmt.Sprintf("https://habr.com/ru/articles/%d/", key))
		if err != nil {
			t.Fatal(err)
		}
		id, _, err := s.AddArticle(t.Context(), addr, 100)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	return ids
}

func batchSQL(t *testing.T, s *Store, query string, args ...any) {
	t.Helper()
	if _, err := s.Writer.ExecContext(t.Context(), query, args...); err != nil {
		t.Fatal(err)
	}
}

func batchPage(t *testing.T, s *Store) Processing {
	t.Helper()
	p, err := s.Processing(t.Context(), 0, 100000)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestBatchCandidatesLimitedCursor(t *testing.T) {
	s := batchDB(t)
	ids := batchArticles(t, s, 15, 11, 10, 19, 20)
	batchSQL(t, s, `UPDATE articles SET status='check' WHERE seq IN (2,5)`)
	rows, err := s.DB.QueryContext(t.Context(), batchCandidates, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer closeRows(rows)
	p, err := BatchCandidates(rows, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	if p.Cursor != 3 || len(p.Waiting) != 1 || p.Waiting[0].ArticleID != ids[2] || p.Check != 2 {
		t.Fatalf("preview: %+v", p)
	}
}

func TestBatchConfirmedPrefixAndStop(t *testing.T) {
	ctx := t.Context()
	s := batchDB(t)
	ids := batchArticles(t, s, 15, 11, 10)
	p := batchPage(t, s).Preview
	if p.Count != 3 || p.Requests != 3 {
		t.Fatalf("preview: %+v", p)
	}
	batchArticles(t, s, 24)
	if _, err := s.StartBatch(ctx, 2, p.Fingerprint, 100); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	b, err := s.StartBatch(ctx, 3, p.Fingerprint, 100)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.StartBatch(ctx, 3, p.Fingerprint, 101); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	first := jobClaim(t, s, 101, 1)
	jobOK(t, s.Wait(ctx, first, 160000, "https://habr.com/en/articles/15/", 1, jobNow(102)))
	jobClaim(t, s, 103, 2)
	page := batchPage(t, s)
	if page.Preview.Count != 1 || page.Preview.Busy != 3 || len(page.History) != 1 || page.NextRetry == nil || *page.NextRetry != 160000 {
		t.Fatalf("page: %+v", page)
	}
	for i, job := range page.History[0].Jobs {
		if job.ArticleID != ids[i] {
			t.Fatal(job)
		}
	}
	for _, action := range []string{"pause", "resume", "pause", "stop"} {
		if err := s.ControlBatch(ctx, b, action, 104); err != nil {
			t.Fatal(err)
		}
		if action == "pause" && batchPage(t, s).NextRetry != nil {
			t.Fatal("paused retry")
		}
	}
	if err := s.ControlBatch(ctx, b, "resume", 105); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	page = batchPage(t, s)
	if page.Preview.Count != 3 || len(page.Running) != 1 || page.Running[0].ArticleID != ids[1] || page.History[0].Finished() != 2 {
		t.Fatalf("after stop: %+v", page)
	}
	jobAssert(t, s, `SELECT next_at=0 AND redirect_url IS NULL AND redirect_hops=0 FROM jobs WHERE id=1`)
	if _, err := s.StartBatch(ctx, 3, p.Fingerprint, 106); !errors.Is(err, ErrConflict) {
		t.Fatal("accepted different articles at the same count", err)
	}
	if _, err := s.StartBatch(ctx, 3, page.Preview.Fingerprint, 107); err != nil {
		t.Fatal(err)
	}
}

func TestBatchRetryExactFailures(t *testing.T) {
	ctx := t.Context()
	s := batchDB(t)
	ids := batchArticles(t, s, 15, 11, 10, 19, 20)
	batchSQL(t, s, `UPDATE articles SET status='check' WHERE seq=3`)
	batchSQL(t, s, `UPDATE articles SET error='unknown' WHERE seq=4`)
	batchSQL(t, s, `UPDATE articles SET status='saved' WHERE seq=5`)
	failures := make(map[source.ArticleID]int64)
	for _, id := range ids[:2] {
		job := jobStart(t, s, id, "refresh", 100)
		failures[id] = job.ID
		jobOK(t, s.Fail(ctx, job, "сбой", false, jobNow(100)))
	}
	p := batchPage(t, s).Preview
	if p.Count != 0 || len(p.Retries) != 2 || p.Failed != 3 || p.Check != 1 || p.Saved != 1 {
		t.Fatalf("preview: %+v", p)
	}
	if _, err := p.SelectedRetries(nil); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	retry, err := p.SelectedRetries(map[source.ArticleID]int64{ids[1]: failures[ids[1]]})
	if err != nil || len(retry) != 1 || retry[0] != p.Retries[1] {
		t.Fatalf("selected retries: %+v, %v", retry, err)
	}
	if _, err := s.RetryBatch(ctx, nil, 101); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	id := ids[1]
	job := jobStart(t, s, id, "refresh", 101)
	jobOK(t, s.Checkpoint(ctx, &job, jobArtifact(id, "html", "auto"), source.Metadata{Title: "До конвертации"}, jobNow(101)))
	if running := batchPage(t, s).Running; len(running) != 1 || running[0].Title != "До конвертации" {
		t.Fatal("missing checkpoint title", running)
	}
	jobOK(t, s.Fail(ctx, job, "сбой", false, jobNow(101)))
	if _, err := s.RetryBatch(ctx, failures, 102); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	if len(batchPage(t, s).History) != 3 {
		t.Fatal("partial retry")
	}
	failures[id] = job.ID
	if _, err := s.RetryBatch(ctx, failures, 103); err != nil {
		t.Fatal(err)
	}
	b := batchPage(t, s).History[0]
	jobAssert(t, s, `SELECT html_id=? FROM jobs WHERE article_id=? ORDER BY id DESC LIMIT 1`, job.HTMLID, id)
	if b.Kind != "retry" || len(b.Jobs) != 2 || b.Jobs[0].ArticleID != ids[0] || b.Jobs[1].Operation != "refresh" {
		t.Fatalf("retry: %+v", b)
	}
}

func TestProcessingHistoryEstimateAndLimits(t *testing.T) {
	s := batchDB(t)
	batchArticles(t, s, 1, 2, 3)
	batchSQL(t, s, `INSERT INTO batches(kind,state,created_at) VALUES ('manual','done',0),('retry','done',0),('single','done',0),('timer','done',0);
 INSERT INTO jobs(article_id,batch_id,operation,state,updated_at) SELECT id,1,'process',CASE seq WHEN 1 THEN 'succeeded' ELSE 'failed' END,4000 FROM articles WHERE seq<=2;
 INSERT INTO jobs(article_id,batch_id,operation,state,updated_at) SELECT id,2,'process','succeeded',6000 FROM articles WHERE seq=2;
 INSERT INTO jobs(article_id,batch_id,operation,state,updated_at) SELECT id,3,'process','succeeded',90000 FROM articles WHERE seq=2;
 INSERT INTO jobs(article_id,batch_id,operation,state,updated_at) SELECT id,4,'process','succeeded',0 FROM articles WHERE seq=2;
 INSERT INTO http_limits VALUES ('b',104000,'rate_limit'),('a',104000,'rate_limit'),('c',104000,'spacing'),('d',100000,'rate_limit'); INSERT INTO worker_status VALUES(1,70000)`)
	page := batchPage(t, s)
	if page.EstimateSeconds != 12 || page.History[3].Failed != 1 || page.Recent || len(page.Limits) != 2 || page.Limits[0].Key != "a" || page.Limits[0].Remaining != 4 {
		t.Fatalf("page: %+v", page)
	}
}
