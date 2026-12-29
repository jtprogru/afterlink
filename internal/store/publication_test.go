//go:build slice && !pgapp

package store

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jtprogru/afterlink/internal/source"
)

func jobArtifact(id source.ArticleID, kind, origin string) Artifact {
	var name [16]byte
	rand.Read(name[:])
	return Artifact{ArticleID: id, Kind: kind, HTMLOrigin: origin, Key: "objects/" + string(id) + "/" + hex.EncodeToString(name[:]) + "." + kind, Size: 42, SHA256: strings.Repeat("a", 64)}
}

func jobStart(t *testing.T, s *Store, id source.ArticleID, op string, ms int64) Job {
	t.Helper()
	ctx := t.Context()
	var jid int64
	jobOK(t, s.Write(ctx, func(tx *sql.Tx) error {
		var hid int64
		var err error
		if op == "browser" {
			hid, err = InsertArtifact(ctx, tx, jobArtifact(id, "html", "manual"))
			if err != nil {
				return err
			}
		}
		jid, err = EnqueueTx(ctx, tx, id, op, hid, 0, ms)
		return err
	}))
	return jobClaim(t, s, ms, jid)
}

func TestPublicationManualAndRetryBehindSourceFailure(t *testing.T) {
	s, id := jobStore(t)
	ctx := t.Context()
	refuse := func(ms int64) {
		j := jobStart(t, s, id, "refresh", ms)
		jobOK(t, s.RecordCheck(ctx, j, "403", true, jobNow(ms)))
		jobOK(t, s.Fail(ctx, j, "403", true, jobNow(ms)))
	}
	refuse(2)
	a := jobStart(t, s, id, "browser", 3)
	h, err := ArtifactByID(ctx, s.DB, id, a.HTMLID)
	jobOK(t, err)
	meta := source.Metadata{Title: "А", Labels: []string{"первая"}, Complexity: "Сложный", ModifiedAt: "2026-01-01T10:00:00Z"}
	if err := s.Publish(ctx, a, jobArtifact(id, "md", ""), meta, "", jobNow(3)); !errors.Is(err, ErrConflict) {
		t.Fatalf("публикация до первой контрольной точки: %v", err)
	}
	jobOK(t, s.Checkpoint(ctx, &a, h, meta, jobNow(4)))
	jobAssert(t, s, `SELECT status='html' AND title='А' AND html_origin='manual' AND NOT manual_pair AND has_error FROM library`)
	jobOK(t, s.Publish(ctx, a, jobArtifact(id, "md", ""), meta, "", jobNow(5)))
	images := jobStart(t, s, id, "images", 6)
	jobOK(t, s.FinishImages(ctx, images, "пропущен рисунок", jobNow(6)))
	refuse(7)
	jobAssert(t, s, `SELECT manual_pair AND unavailable_since=2 AND checked_at=7 AND NOT has_error AND retry_id=0 FROM library`)
	jobAssert(t, s, `SELECT sum(state='failed')=2 AND sum(state='succeeded')=2 AND sum(source_failure)=2 FROM jobs`)
	if _, err = s.Enqueue(ctx, id, "retry", 0, 0, 8); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	b := jobStart(t, s, id, "refresh", 9)
	jobOK(t, s.RecordCheck(ctx, b, "", false, jobNow(9)))
	meta = source.Metadata{Title: "Б"}
	jobOK(t, s.Checkpoint(ctx, &b, jobArtifact(id, "html", "auto"), meta, jobNow(10)))
	jobAssert(t, s, `SELECT title='А' AND html_id=? AND unavailable_since IS NULL FROM library`, a.HTMLID)
	jobOK(t, s.Fail(ctx, b, "конвертация", false, jobNow(11)))
	refuse(12)
	jobAssert(t, s, `SELECT retry_id=? AND error='конвертация' AND has_error FROM library`, b.ID)
	if _, err = s.Enqueue(ctx, id, "retry", 0, b.ID+1, 13); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	var retryID int64
	jobOK(t, s.Write(ctx, func(tx *sql.Tx) error {
		var batch int64
		if err := tx.QueryRow(`INSERT INTO batches(kind,created_at) VALUES('retry',13) RETURNING id`).Scan(&batch); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO http_limits VALUES('habr.com',100,'rate_limit')`); err != nil {
			return err
		}
		var err error
		retryID, err = AddJobTx(ctx, tx, batch, id, "retry", 0, b.ID, 13)
		return err
	}))
	retry := jobClaim(t, s, 13, retryID)
	if retry.Operation != "refresh" || retry.HTMLID != b.HTMLID || retry.Attempts != 0 {
		t.Fatal("потерян HTML повтора")
	}
	jobOK(t, s.Publish(ctx, retry, jobArtifact(id, "md", ""), meta, "", jobNow(14)))
	jobAssert(t, s, `SELECT title='Б' AND labels='[]' AND modified_at IS NULL AND published_at IS NULL AND complexity='' AND html_origin='auto' AND retry_id=0 AND has_error AND checked_at=12 AND error IS NULL FROM library`)
	versions, err := History(ctx, s.DB, id)
	jobOK(t, err)
	if len(versions) != 3 || versions[0].HTML.ID != b.HTMLID || versions[1].HTML != h || versions[2].MD.ID != 0 || versions[1].Meta.Title != "А" {
		t.Fatal("история версий")
	}
}

func TestPublicationRollbackAndLostLease(t *testing.T) {
	s, id := jobStore(t)
	ctx := t.Context()
	_, err := s.Writer.Exec(`UPDATE articles SET title='Из ленты'`)
	jobOK(t, err)
	a := jobStart(t, s, id, "process", 1)
	meta := source.Metadata{Title: "А", Author: "Автор", Hubs: []string{"Go"}}
	jobOK(t, s.Checkpoint(ctx, &a, jobArtifact(id, "html", "auto"), meta, jobNow(2)))
	md := jobArtifact(id, "md", "")
	invalid := meta
	invalid.ModifiedAt = "не дата"
	if err := s.Publish(ctx, a, md, invalid, "", jobNow(3)); !errors.Is(err, ErrInvalid) {
		t.Fatalf("недопустимая дата: %v", err)
	}
	b := jobClaim(t, s, 60001, a.ID)
	if a.HTMLID == 0 || b.HTMLID != a.HTMLID || b.SnapshotID != a.SnapshotID {
		t.Fatal("потеряна контрольная точка")
	}
	if err := s.BindImage(ctx, a, strings.Repeat("d", 64), jobArtifact(id, "img", ""), "image/png", jobNow(60002)); !errors.Is(err, ErrLease) {
		t.Fatal(err)
	}
	if err := s.Publish(ctx, a, md, meta, "", jobNow(60002)); !errors.Is(err, ErrLease) {
		t.Fatal(err)
	}
	stale := b
	stale.SnapshotID++
	if err := s.Publish(ctx, stale, md, meta, "", jobNow(60002)); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	_, err = s.Writer.Exec(`CREATE TEMP TRIGGER fail_finish BEFORE UPDATE ON jobs WHEN new.state='succeeded' BEGIN SELECT RAISE(ABORT,'сбой'); END`)
	jobOK(t, err)
	if err = s.Publish(ctx, b, md, meta, "", jobNow(60002)); err == nil {
		t.Fatal("успех при откате")
	}
	jobAssert(t, s, `SELECT (SELECT count(*) FROM artifacts)=1 AND (SELECT count(*) FROM snapshots)=1 AND state='running' FROM jobs`)
	jobAssert(t, s, `SELECT status='html' AND title='Из ленты' AND author='Автор' AND current_snapshot_id=? FROM articles`, a.SnapshotID)
	_, err = s.Writer.Exec(`DROP TRIGGER fail_finish; UPDATE batches SET state='paused'`)
	jobOK(t, err)
	jobOK(t, s.Publish(ctx, b, md, meta, "", jobNow(60003)))
	jobAssert(t, s, `SELECT status='saved' AND title='Из ленты' AND hubs='["Go"]' FROM articles`)
	jobAssert(t, s, `SELECT state='done' FROM batches`)
}

func TestPublicationImagesBoundToHTML(t *testing.T) {
	s, id := jobStore(t)
	ctx := t.Context()
	j := jobStart(t, s, id, "browser", 1)
	h, err := ArtifactByID(ctx, s.DB, id, j.HTMLID)
	jobOK(t, err)
	meta := source.Metadata{Title: "А"}
	jobOK(t, s.Checkpoint(ctx, &j, h, meta, jobNow(2)))
	hash := strings.Repeat("d", 64)
	img := jobArtifact(id, "img", "")
	jobOK(t, s.BindImage(ctx, j, hash, img, "image/png", jobNow(3)))
	jobOK(t, s.Publish(ctx, j, jobArtifact(id, "md", ""), meta, "", jobNow(4)))
	images := jobStart(t, s, id, "images", 5)
	img2 := jobArtifact(id, "img", "")
	jobOK(t, s.BindImage(ctx, images, hash, img2, "image/jpeg", jobNow(6)))
	got, mime, err := JobImage(ctx, s.DB, j, hash)
	jobOK(t, err)
	if got.Key != img2.Key || mime != "image/jpeg" {
		t.Fatal("рисунок не заменён")
	}
	jobAssert(t, s, `SELECT count(*)=2 FROM artifacts WHERE kind='img'`)
	jobOK(t, s.Fail(ctx, images, "рисунок", false, jobNow(7)))
	r := jobStart(t, s, id, "rebuild", 8)
	jobOK(t, s.Publish(ctx, r, jobArtifact(id, "md", ""), meta, "", jobNow(9)))
	j = jobStart(t, s, id, "refresh", 10)
	jobOK(t, s.Fail(ctx, j, "403", true, jobNow(10)))
	jobAssert(t, s, `SELECT retry_id=? AND has_error FROM library`, images.ID)
	j = jobStart(t, s, id, "browser", 11)
	if _, _, err := JobImage(ctx, s.DB, j, hash); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	jobOK(t, s.Publish(ctx, j, jobArtifact(id, "md", ""), source.Metadata{Title: "В"}, "", jobNow(12)))
	jobAssert(t, s, `SELECT retry_id=0 AND NOT has_error AND title='В' FROM library`)
}

func TestPublicationCorruptionRequiresLeaseAndMatchingHTML(t *testing.T) {
	s, id := jobStore(t)
	ctx := t.Context()
	a := jobStart(t, s, id, "browser", 1)
	h, err := ArtifactByID(ctx, s.DB, id, a.HTMLID)
	jobOK(t, err)
	meta := source.Metadata{Title: "А"}
	jobOK(t, s.Checkpoint(ctx, &a, h, meta, jobNow(2)))
	jobOK(t, s.Publish(ctx, a, jobArtifact(id, "md", ""), meta, "", jobNow(3)))
	b := jobStart(t, s, id, "browser", 4)
	jobOK(t, s.FailCorrupt(ctx, b, "повреждён HTML", jobNow(5)))
	jobAssert(t, s, `SELECT status='saved' AND retry_id=? FROM library`, b.ID)
	j := jobStart(t, s, id, "rebuild", 6)
	if err := s.FailCorrupt(ctx, j, "повреждён HTML", jobNow(60006)); !errors.Is(err, ErrLease) {
		t.Fatal(err)
	}
	jobAssert(t, s, `SELECT status='saved' AND busy FROM library`)
	current := jobClaim(t, s, 60006, j.ID)
	jobOK(t, s.FailCorrupt(ctx, current, "повреждён HTML", jobNow(60007)))
	jobAssert(t, s, `SELECT status='check' AND NOT busy AND retry_id=0 FROM library`)
}

func TestPublicationCommitFailure(t *testing.T) {
	s, id := jobStore(t)
	ctx := t.Context()
	j := jobStart(t, s, id, "process", 1)
	meta := source.Metadata{Title: "А"}
	jobOK(t, s.Checkpoint(ctx, &j, jobArtifact(id, "html", "auto"), meta, jobNow(2)))
	// Deferred constraints reject COMMIT only after the snapshot, job and batch have all been written.
	_, err := s.Writer.Exec(`CREATE TEMP TABLE parents(id INTEGER PRIMARY KEY);
		CREATE TEMP TABLE children(id INTEGER REFERENCES parents(id) DEFERRABLE INITIALLY DEFERRED);
		CREATE TEMP TRIGGER fail_commit AFTER UPDATE ON batches WHEN new.state='done'
		BEGIN INSERT INTO children VALUES(1); END`)
	jobOK(t, err)
	err = s.Publish(ctx, j, jobArtifact(id, "md", ""), meta, "", jobNow(3))
	if err == nil || !strings.Contains(err.Error(), "FOREIGN KEY") {
		t.Fatalf("ожидался отказ при commit: %v", err)
	}
	jobAssert(t, s, `SELECT status='html' AND busy FROM library`)
	jobOK(t, s.Writer.Close())
	reopened, err := Open(ctx, s.Dir, false)
	jobOK(t, err)
	t.Cleanup(func() { jobOK(t, reopened.Close()) })
	jobAssert(t, reopened, `SELECT status='html' AND current_snapshot_id=? AND md_id=0 AND busy FROM library`, j.SnapshotID)
	jobAssert(t, reopened, `SELECT (SELECT count(*) FROM artifacts)=1 AND (SELECT count(*) FROM snapshots)=1 AND state='active' FROM batches`)
}

func TestPublicationConcurrentReader(t *testing.T) {
	s, id := jobStore(t)
	ctx := t.Context()
	a := jobStart(t, s, id, "process", 1)
	ma := source.Metadata{Title: "А"}
	jobOK(t, s.Checkpoint(ctx, &a, jobArtifact(id, "html", "auto"), ma, jobNow(2)))
	mdA := jobArtifact(id, "md", "")
	jobOK(t, s.Publish(ctx, a, mdA, ma, "", jobNow(3)))
	b := jobStart(t, s, id, "refresh", 4)
	mb := source.Metadata{Title: "Б"}
	mdB := jobArtifact(id, "md", "")
	jobOK(t, s.Checkpoint(ctx, &b, jobArtifact(id, "html", "auto"), mb, jobNow(5)))
	read, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	jobOK(t, err)
	defer rollbackTestTx(t, read)
	before, err := GetSnapshot(ctx, read, id, 0)
	jobOK(t, err)
	started := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- s.Publish(ctx, b, mdB, mb, "", func() time.Time { close(started); return time.UnixMilli(6) })
	}()
	select {
	case <-started:
	case err := <-done:
		t.Fatalf("нет транзакции: %v", err)
	}
	during, err := GetSnapshot(ctx, read, id, 0)
	jobOK(t, err)
	jobOK(t, read.Commit())
	jobOK(t, <-done)
	after, err := GetSnapshot(ctx, s.DB, id, 0)
	jobOK(t, err)
	if before.ID != during.ID || during.HTML.ID != a.HTMLID || during.MD.Key != mdA.Key || during.Meta.Title != "А" || after.HTML.ID != b.HTMLID || after.MD.Key != mdB.Key || after.Meta.Title != "Б" {
		t.Fatal("смешаны редакции")
	}
}
