//go:build slice && !pgapp

package store

import (
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/jtprogru/afterlink/internal/source"
)

func jobOK(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func jobStore(t *testing.T) (*Store, source.ArticleID) {
	t.Helper()
	dir := filepath.Join(physicalTemp(t), "root")
	ctx := t.Context()
	jobOK(t, Init(ctx, dir))
	s, err := Open(ctx, dir, false)
	jobOK(t, err)
	t.Cleanup(func() { jobOK(t, s.Close()) })
	addr, err := source.Resolve("https://habr.com/ru/articles/42/")
	jobOK(t, err)
	id, _, err := s.AddArticle(ctx, addr, 1)
	jobOK(t, err)
	return s, id
}

func jobNow(ms int64) func() time.Time { return func() time.Time { return time.UnixMilli(ms) } }

func jobAssert(t *testing.T, s *Store, query string, args ...any) {
	t.Helper()
	var ok bool
	jobOK(t, s.DB.QueryRowContext(t.Context(), query, args...).Scan(&ok))
	if !ok {
		t.Fatalf("условие не выполнено: %s %v", query, args)
	}
}

func jobClaim(t *testing.T, s *Store, ms int64, want int64) Job {
	t.Helper()
	j, err := s.Claim(t.Context(), jobNow(ms))
	jobOK(t, err)
	if j.ID != want {
		t.Fatalf("получено задание %d вместо %d", j.ID, want)
	}
	return j
}

func TestClaimConcurrentEnqueueAndLease(t *testing.T) {
	s, id := jobStore(t)
	ctx := t.Context()
	s2, err := Open(ctx, s.Dir, false)
	jobOK(t, err)
	t.Cleanup(func() { jobOK(t, s2.Close()) })
	start := make(chan struct{})
	results := make(chan error, 2)
	for _, db := range []*Store{s, s2} {
		go func() {
			<-start
			jid, err := db.Enqueue(ctx, id, "process", 0, 0, 1)
			if err == nil && jid != 1 {
				err = fmt.Errorf("дубликат задания %d", jid)
			}
			results <- err
		}()
	}
	close(start)
	for range 2 {
		jobOK(t, <-results)
	}
	jobAssert(t, s, `SELECT count(*)=1 FROM batches`)
	if _, err := s.Enqueue(ctx, id, "browser", 42, 0, 1); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	claims := make(chan Job, 2)
	for _, db := range []*Store{s, s2} {
		go func() { j, err := db.Claim(ctx, jobNow(2)); claims <- j; results <- err }()
	}
	for range 2 {
		jobOK(t, <-results)
	}
	j, other := <-claims, <-claims
	if j.ID == 0 {
		j, other = other, j
	}
	if j.ID != 1 || other.ID != 0 || j.Token == "" {
		t.Fatal("неэксклюзивный захват")
	}
	jobOK(t, s.Renew(ctx, j, jobNow(10002)))
	jobClaim(t, s2, 60002, 0)
	if err := s.Renew(ctx, j, jobNow(70002)); !errors.Is(err, ErrLease) {
		t.Fatal(err)
	}
	newJob := jobClaim(t, s2, 70002, 1)
	if j.Token == newJob.Token {
		t.Fatal("повтор токена")
	}
	for _, err := range []error{
		s.Stage(ctx, j, "verify", nil), s.RecordCheck(ctx, j, "403", true, jobNow(70003)),
		s.Fail(ctx, j, "сбой", true, jobNow(70003)), s.Retry(ctx, j, "сбой", 80000, jobNow(70003)),
		s.Write(ctx, func(tx *sql.Tx) error { return AuthorizeJob(ctx, tx, j, true, 70003) }),
	} {
		if !errors.Is(err, ErrLease) {
			t.Fatalf("запись старого владельца: %v", err)
		}
	}
	jobAssert(t, s, `SELECT checked_at IS NULL AND error IS NULL FROM articles`)
	jobAssert(t, s, `SELECT state='running' AND attempts=0 FROM jobs`)
	jobOK(t, s.Heartbeat(ctx, jobNow(200)))
	jobOK(t, s2.Heartbeat(ctx, jobNow(100)))
	jobAssert(t, s, `SELECT heartbeat_at=200 FROM worker_status`)
}

func TestGenericRedirectWait(t *testing.T) {
	s, _ := jobStore(t)
	ctx := t.Context()
	a, err := source.Resolve("https://notes.example/entry?utm_source=rss")
	jobOK(t, err)
	id, _, err := s.AddArticle(ctx, a, 1)
	jobOK(t, err)
	_, err = s.Enqueue(ctx, id, "process", 0, 0, 1)
	jobOK(t, err)
	j := jobClaim(t, s, 1, 1)
	for _, raw := range []string{"https://notes.example/entry", a.URL + "&x=1"} {
		if err := s.Wait(ctx, j, 100, raw, 1, jobNow(2)); !errors.Is(err, ErrInvalid) {
			t.Fatal("изменился ключ", err)
		}
	}
	j.Address.URL += "/"
	if err := s.Wait(ctx, j, 100, a.URL, 1, jobNow(2)); !errors.Is(err, ErrInvalid) {
		t.Fatal("подмена адреса задания", err)
	}
	j.Address, err = source.Resolve("https://notes.example/other")
	jobOK(t, err)
	if err := s.Wait(ctx, j, 100, j.Address.URL, 1, jobNow(2)); !errors.Is(err, ErrInvalid) {
		t.Fatal("переход к другой статье", err)
	}
}

func TestSingleJobRetryAndRedirect(t *testing.T) {
	s, id := jobStore(t)
	ctx := t.Context()
	_, err := s.Enqueue(ctx, id, "refresh", 0, 0, 1)
	jobOK(t, err)
	j := jobClaim(t, s, 1, 1)
	jobOK(t, s.Wait(ctx, j, 50, "", 0, jobNow(2)))
	jobClaim(t, s, 49, 0)
	j = jobClaim(t, s, 50, 1)
	if j.Attempts != 0 {
		t.Fatal(j.Attempts)
	}
	jobOK(t, s.Write(ctx, func(tx *sql.Tx) error { return AuthorizeJob(ctx, tx, j, true, 51) }))
	const target = "https://habr.com/en/articles/42/"
	jobOK(t, s.Wait(ctx, j, 100, target, 1, jobNow(52)))
	j = jobClaim(t, s, 100, 1)
	if j.Attempts != 1 || j.RedirectURL != target || j.RedirectHops != 1 || j.Stage != "download" {
		t.Fatal("потерян переход")
	}
	err = s.Write(ctx, func(tx *sql.Tx) error {
		if err := AuthorizeJob(ctx, tx, j, false, 101); err != nil {
			return err
		}
		return ErrConflict
	})
	if !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	jobAssert(t, s, `SELECT redirect_url=? AND redirect_hops=1 FROM jobs`, target)
	jobOK(t, s.Write(ctx, func(tx *sql.Tx) error { return AuthorizeJob(ctx, tx, j, false, 101) }))
	jobAssert(t, s, `SELECT redirect_url IS NULL AND redirect_hops=0 AND attempts=1 FROM jobs`)
	jobOK(t, s.Retry(ctx, j, "503", 400, jobNow(103)))
	jobAssert(t, s, `SELECT checked_at=103 AND check_error='503' FROM articles`)
	jobClaim(t, s, 399, 0)
	j = jobClaim(t, s, 400, 1)
	if j.Attempts != 1 || j.RedirectHops != 0 || j.RedirectURL != "" {
		t.Fatal("повтор попытки")
	}
	jobOK(t, s.Write(ctx, func(tx *sql.Tx) error { return AuthorizeJob(ctx, tx, j, true, 401) }))
	jobOK(t, s.RecordCheck(ctx, j, "403", true, jobNow(402)))
	j = jobClaim(t, s, 60400, 1)
	jobOK(t, s.Fail(ctx, j, "лимит", false, jobNow(60401)))
	jobAssert(t, s, `SELECT state='failed' AND attempts=2 AND NOT source_failure FROM jobs`)
	jobAssert(t, s, `SELECT checked_at=402 AND unavailable_since=402 AND retry_id=1 FROM library`)
	jobAssert(t, s, `SELECT state='done' FROM batches`)
	_, err = s.Enqueue(ctx, id, "retry", 0, 0, 60402)
	jobOK(t, err)
	j = jobClaim(t, s, 60402, 2)
	if j.Attempts != 0 || j.Operation != "refresh" {
		t.Fatal("повтор не сбросил счётчик")
	}
}

func TestJobBatchThrottlePauseStop(t *testing.T) {
	s, id := jobStore(t)
	ctx := t.Context()
	jobOK(t, s.Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.Exec(`INSERT INTO batches(kind,created_at) VALUES('manual',1); INSERT INTO http_limits VALUES('habr.com',100,'spacing')`); err != nil {
			return err
		}
		_, err := AddJobTx(ctx, tx, 1, id, "process", 0, 0, 1)
		return err
	}))
	jobClaim(t, s, 99, 0)
	j := jobClaim(t, s, 100, 1)
	_, err := s.Writer.Exec(`UPDATE batches SET state='paused'`)
	jobOK(t, err)
	jobClaim(t, s, 60100, 0)
	_, err = s.Writer.Exec(`UPDATE batches SET state='stopped'`)
	jobOK(t, err)
	jobClaim(t, s, 60101, 0)
	jobAssert(t, s, `SELECT state='cancelled' AND token IS NULL FROM jobs WHERE id=?`, j.ID)
	_, err = s.Enqueue(ctx, id, "process", 0, 0, 60102)
	jobOK(t, err)
	j = jobClaim(t, s, 60102, 2)
	_, err = s.Writer.Exec(`UPDATE batches SET state='stopped'`)
	jobOK(t, err)
	jobOK(t, s.Retry(ctx, j, "429", 70000, jobNow(60103)))
	jobAssert(t, s, `SELECT count(*)=2 FROM jobs WHERE state='cancelled' AND next_at=0`)
}
