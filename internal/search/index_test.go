//go:build (slice || acceptance) && !pgapp

package search

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jtprogru/afterlink/internal/archive"
	"github.com/jtprogru/afterlink/internal/article"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
	"golang.org/x/sys/unix"
)

func find(t *testing.T, s *store.Store, q string) Results {
	t.Helper()
	r, err := Find(t.Context(), s, url.Values{"q": {q}})
	check(t, err)
	return r
}

func library(t *testing.T) *store.Store {
	t.Helper()
	p, err := filepath.EvalSymlinks(t.TempDir())
	check(t, err)
	dir := filepath.Join(p, "Поиск % ?#")
	check(t, store.Init(t.Context(), dir))
	s, err := store.Open(t.Context(), dir, false)
	check(t, err)
	t.Cleanup(func() { check(t, s.Close()) })
	return s
}

func publish(t *testing.T, s *store.Store, num, title, body string) store.Snapshot {
	t.Helper()
	ctx := t.Context()
	addr, err := source.Resolve("https://habr.com/ru/articles/" + num + "/")
	check(t, err)
	id, _, err := s.AddArticle(ctx, addr, 1)
	check(t, err)
	h, err := archive.Put(ctx, s.Dir, id, "html", "manual", []byte("<p>text</p>"))
	check(t, err)
	check(t, s.EnqueueBrowser(ctx, h, 1))
	j, err := s.Claim(ctx, nil)
	check(t, err)
	h.ID = j.HTMLID
	meta := source.Metadata{Title: title, Author: "Ирина"}
	check(t, s.Checkpoint(ctx, &j, h, meta, nil))
	md, err := archive.Put(ctx, s.Dir, id, "md", "", []byte("# "+title+"\n\n[Оригинал]("+addr.URL+")\n\nСложность: Не указана"+article.HeaderBoundary+body))
	check(t, err)
	check(t, s.Publish(ctx, j, md, meta, "", nil))
	sn, err := store.GetSnapshot(ctx, s.DB, id, 0)
	check(t, err)
	return sn
}

func rawCount(t *testing.T, s *store.Store, q string, want int) {
	t.Helper()
	db, err := connect(filepath.Join(s.Dir, indexName), "ro")
	check(t, err)
	defer func() { check(t, db.Close()) }()
	var n int
	check(t, db.QueryRow(`SELECT count(*) FROM documents_fts WHERE documents_fts MATCH ?`, q).Scan(&n))
	if n != want {
		t.Fatalf("MATCH %s=%d, want %d", q, n, want)
	}
}

func TestFTS5Build(t *testing.T) {
	s := library(t)
	ctx := t.Context()
	before, err := os.ReadDir(s.Dir)
	check(t, err)
	if _, err = Status(ctx, s); err == nil {
		t.Fatal("status ready")
	}
	if _, err = Update(ctx, s); err == nil {
		t.Fatal("implicit build")
	}
	check(t, Notify(ctx, s, ""))
	after, err := os.ReadDir(s.Dir)
	check(t, err)
	if len(before) != len(after) {
		t.Fatal("created files")
	}
	_, err = Rebuild(ctx, s)
	check(t, err)
	_, err = Status(ctx, s)
	check(t, err)
	_, err = Update(ctx, s)
	check(t, err)
	for _, name := range []string{indexName, writerName, generationName} {
		f, err := os.Lstat(filepath.Join(s.Dir, name))
		check(t, err)
		if f.Mode() != 0600 {
			t.Fatal(name, f.Mode())
		}
	}
}

func TestCurrentSnapshotReplacesTerms(t *testing.T) {
	s := library(t)
	ctx := t.Context()
	sn := publish(t, s, "42", "Когда API отвечает", "## Раздел\n\nfirsttag hello")
	check(t, Notify(ctx, s, sn.ArticleID))
	_, err := Rebuild(ctx, s)
	check(t, err)
	rawCount(t, s, "firsttag AND hello", 1)
	next := publish(t, s, "42", "Когда API отвечает", "secondtag hello")
	if sn.ID == next.ID {
		t.Fatal("same version")
	}
	if r := find(t, s, "firsttag hello"); len(r.Hits) != 0 || !r.Skipped {
		t.Fatal(r)
	}
	for range 2 {
		check(t, Notify(ctx, s, sn.ArticleID))
	}
	rawCount(t, s, "firsttag AND hello", 0)
	rawCount(t, s, "secondtag AND hello", 1)
	if r := find(t, s, "secondtag hello"); len(r.Hits) != 1 || r.Hits[0].SnapshotID != next.ID || r.Hits[0].BlockNo != 1 {
		t.Fatal(r)
	}
	_, err = Update(ctx, s)
	check(t, err)
	_, err = s.Writer.Exec(`UPDATE articles SET title='renamed'`)
	check(t, err)
	_, err = Update(ctx, s)
	check(t, err)
	rawCount(t, s, "renamed", 1)
	rawCount(t, s, "API", 0)
	db, err := connect(filepath.Join(s.Dir, indexName), "rw")
	check(t, err)
	defer func() { check(t, db.Close()) }()
	var n int
	check(t, db.QueryRow(`SELECT count(*) FROM blocks`).Scan(&n))
	if n != 1 {
		t.Fatal(n)
	}
	_, err = db.Exec(`CREATE TEMP TRIGGER broken BEFORE INSERT ON blocks BEGIN SELECT RAISE(ABORT,'fail'); END`)
	check(t, err)
	publish(t, s, "42", "Когда API отвечает", "thirdtag")
	if _, err = reconcile(ctx, s, db, []source.ArticleID{sn.ArticleID}); err == nil {
		t.Fatal("expected failure")
	}
	rawCount(t, s, "secondtag", 1)
	rawCount(t, s, "thirdtag", 0)
}

func TestRebuildSwitch(t *testing.T) {
	s := library(t)
	ctx := t.Context()
	sn := publish(t, s, "42", "A", "hello")
	_, err := Rebuild(ctx, s)
	check(t, err)
	file := filepath.Join(s.Dir, sn.MD.Key)
	original, err := os.ReadFile(file)
	check(t, err)
	check(t, os.WriteFile(file, []byte("broken"), 0600))
	if _, err = Rebuild(ctx, s); err == nil {
		t.Fatal("lost all")
	}
	rawCount(t, s, "hello", 1)
	publish(t, s, "43", "B", "newcomer")
	if _, err = Rebuild(ctx, s); !errors.Is(err, ErrPartial) {
		t.Fatal(err)
	}
	rawCount(t, s, "hello", 1)
	rawCount(t, s, "newcomer", 0)
	if r := find(t, s, "hello"); !r.Skipped || len(r.Hits) != 0 {
		t.Fatal(r)
	}
	check(t, os.WriteFile(file, original, 0600))
	stop, cancel := context.WithCancel(ctx)
	cancel()
	if _, err = Rebuild(stop, s); err == nil {
		t.Fatal("cancelled")
	}
	rawCount(t, s, "hello", 1)
	p := filepath.Join(s.Dir, indexName)
	for _, suffix := range []string{"-journal", "-wal", "-shm"} {
		check(t, os.Symlink(file, p+suffix))
		if _, err = Rebuild(ctx, s); err == nil {
			t.Fatal("sidecar", suffix)
		}
		check(t, os.Remove(p+suffix))
	}
	foreign := library(t)
	publish(t, foreign, "42", "B", "secret")
	_, err = Rebuild(ctx, foreign)
	check(t, err)
	other, err := os.ReadFile(filepath.Join(foreign.Dir, indexName))
	check(t, err)
	for _, mode := range []string{"symlink", "foreign", "unknown"} {
		check(t, os.Remove(p))
		switch mode {
		case "symlink":
			check(t, os.Symlink(file, p))
		case "foreign":
			check(t, os.WriteFile(p, other, 0600))
		default:
			check(t, os.WriteFile(p, []byte("unknown"), 0600))
		}
		if _, err = Status(ctx, s); err == nil {
			t.Fatal(mode)
		}
		if _, err = Rebuild(ctx, s); err == nil {
			t.Fatal(mode)
		}
		if _, err = Update(ctx, s); err == nil {
			t.Fatal(mode)
		}
	}
}

func TestIndexWriterFence(t *testing.T) {
	if len(os.Args) == 4 && os.Args[2] == "child" {
		dir := os.Args[3]
		s, err := store.Open(t.Context(), dir, true)
		check(t, err)
		defer func() { check(t, s.Close()) }()
		if _, err = Update(t.Context(), s); !errors.Is(err, ErrBusy) {
			t.Fatal(err)
		}
		return
	}
	s := library(t)
	ctx := t.Context()
	sn := publish(t, s, "42", "A", "hello")
	_, err := Rebuild(ctx, s)
	check(t, err)
	f, err := os.Open(filepath.Join(s.Dir, writerName))
	check(t, err)
	defer func() { check(t, f.Close()) }()
	check(t, unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB))
	if err = Notify(ctx, s, sn.ArticleID); !errors.Is(err, ErrBusy) {
		t.Fatal(err)
	}
	if r := find(t, s, "hello"); len(r.Hits) != 1 {
		t.Fatal(r)
	}
	if report, err := Status(ctx, s); !errors.Is(err, ErrBusy) || !strings.Contains(report, "занят") {
		t.Fatal(report, err)
	}
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestIndexWriterFence$", "child", s.Dir)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
}

func TestForeignWALNeverCreatesSidecars(t *testing.T) {
	s := library(t)
	ctx := t.Context()
	_, err := Rebuild(ctx, s)
	check(t, err)
	path := filepath.Join(s.Dir, indexName)
	db, err := connect(path, "rw")
	check(t, err)
	_, err = db.Exec(`PRAGMA journal_mode=WAL`)
	check(t, err)
	check(t, db.Close())
	for _, cmd := range []func(context.Context, *store.Store) (string, error){Status, Update, Rebuild} {
		if _, err := cmd(ctx, s); err == nil {
			t.Fatal("accepted WAL")
		}
		for _, suffix := range []string{"-wal", "-shm"} {
			if _, err := os.Lstat(path + suffix); !os.IsNotExist(err) {
				t.Fatal("created", suffix, err)
			}
		}
	}
}

func TestSameBytesNewKeyAndDelayedNotification(t *testing.T) {
	s := library(t)
	ctx := t.Context()
	sn := publish(t, s, "1", "A", "hello")
	_, err := Rebuild(ctx, s)
	check(t, err)
	first := find(t, s, "hello")
	if len(first.Hits) != 1 {
		t.Fatal(first)
	}
	next := publish(t, s, "1", "A", "hello")
	if sn.MD.SHA256 != next.MD.SHA256 || sn.MD.Key == next.MD.Key {
		t.Fatal("wrong fixture")
	}
	if _, err := Fragment(ctx, s, sn.ArticleID, sn.ID, 1, MapVersion); !errors.Is(err, ErrChanged) {
		t.Fatal(err)
	}
	if report, err := Status(ctx, s); err != nil || !strings.Contains(report, "расхождений с каталогом: 1") {
		t.Fatal(report, err)
	}
	if err := CheckCatalog(ctx, s); !errors.Is(err, ErrPartial) {
		t.Fatal("FTS5 не заметил другой снимок с теми же байтами", err)
	}
	check(t, Notify(ctx, s, sn.ArticleID))
	check(t, CheckCatalog(ctx, s))
	last := find(t, s, "hello")
	if first.Completed != last.Completed || len(last.Hits) != 1 || last.Hits[0].SnapshotID != next.ID || first.Generation == last.Generation {
		t.Fatal(first, last)
	}
}

func TestUnfinishedJournal(t *testing.T) {
	s := library(t)
	ctx := t.Context()
	_, err := Rebuild(ctx, s)
	check(t, err)
	path := filepath.Join(s.Dir, indexName+"-journal")
	check(t, os.WriteFile(path, []byte("unowned"), 0600))
	for _, cmd := range []func(context.Context, *store.Store) (string, error){Status, Update, Rebuild} {
		if _, err := cmd(ctx, s); !errors.Is(err, ErrDamaged) {
			t.Fatal(err)
		}
		data, err := os.ReadFile(path)
		check(t, err)
		if string(data) != "unowned" {
			t.Fatal("journal changed")
		}
	}
}

func TestGenerationFence(t *testing.T) {
	s := library(t)
	ctx := t.Context()
	publish(t, s, "1", "A", "hello")
	_, err := Rebuild(ctx, s)
	check(t, err)
	path := filepath.Join(s.Dir, indexName)
	before, err := os.Lstat(path)
	check(t, err)
	err = readIndex(ctx, s, func(tx *sql.Tx) error {
		guard, err := lock(ctx, filepath.Join(s.Dir, generationName), false, unix.LOCK_EX|unix.LOCK_NB)
		if guard != nil {
			check(t, guard.Close())
		}
		if !errors.Is(err, ErrBusy) {
			t.Fatal("reader not fenced", err)
		}
		var n int
		if err = tx.QueryRow(`SELECT count(*) FROM documents_fts WHERE documents_fts MATCH 'hello'`).Scan(&n); err != nil || n != 1 {
			t.Fatal(n, err)
		}
		return nil
	})
	check(t, err)
	_, err = Rebuild(ctx, s)
	check(t, err)
	after, err := os.Lstat(path)
	check(t, err)
	if os.SameFile(before, after) {
		t.Fatal("generation not replaced")
	}
	rawCount(t, s, "hello", 1)
	db, err := connect(path, "rw")
	check(t, err)
	defer func() { check(t, db.Close()) }()
	_, err = db.Exec(`UPDATE blocks SET end=99999`)
	check(t, err)
	if !errors.Is(verify(ctx, db), ErrDamaged) {
		t.Fatal("accepted invalid ranges")
	}
}
