// Package search builds and verifies a disposable full-text index of published Markdown.
package search

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/jtprogru/afterlink/internal/store"
	"golang.org/x/sys/unix"
)

const (
	indexName      = "search.sqlite3"
	writerName     = "search.writer.lock"
	generationName = "search.generation.lock"
	MapVersion     = "1"
	format         = "1/gfm-" + MapVersion + "/unicode61-1"
)

type fragmentError string

func (e fragmentError) Error() string { return string(e) }

var (
	ErrMissing      = errors.New("индекс ещё не построен")
	ErrBusy         = errors.New("индекс занят")
	ErrIncompatible = errors.New("несовместимый или чужой индекс")
	ErrDamaged      = errors.New("индекс повреждён или остался незавершённый журнал")
	ErrUnavailable  = errors.New("индекс недоступен")
	ErrPartial      = errors.New("часть текстов пропущена")

	ErrChanged error = fragmentError("Редакция изменилась, повторите поиск")
	ErrFile    error = fragmentError("Не удалось подтвердить целостность фрагмента")
)

const ddl = `PRAGMA application_id=1095521107;
CREATE TABLE index_meta (
 id INTEGER PRIMARY KEY CHECK(id=1),binding TEXT NOT NULL,format TEXT NOT NULL,generation TEXT NOT NULL,
 completed INTEGER NOT NULL DEFAULT 0,report TEXT NOT NULL DEFAULT '{}'
) STRICT;
CREATE TABLE documents (
 seq INTEGER PRIMARY KEY,article_id TEXT UNIQUE NOT NULL CHECK(length(article_id)=64 AND article_id NOT GLOB '*[^0-9a-f]*'),
 snapshot_id INTEGER NOT NULL,md_id INTEGER NOT NULL,md_key TEXT NOT NULL,size INTEGER NOT NULL,sha256 TEXT NOT NULL,
 title TEXT NOT NULL,author TEXT NOT NULL,site TEXT NOT NULL,url TEXT NOT NULL,published_at TEXT NOT NULL,runes INTEGER NOT NULL
) STRICT;
CREATE TABLE blocks (
 article_id TEXT NOT NULL REFERENCES documents(article_id),block_no INTEGER NOT NULL,kind TEXT NOT NULL,
 section TEXT NOT NULL,start INTEGER NOT NULL CHECK(start>=0),end INTEGER NOT NULL CHECK(end>start),PRIMARY KEY(article_id,block_no)
) STRICT;
CREATE VIRTUAL TABLE documents_fts USING fts5(title,headings,body,tokenize='unicode61');`

func connect(path, mode string) (*sql.DB, error) {
	params := url.Values{"mode": {mode}, "_pragma": {"foreign_keys(ON)", "synchronous(FULL)", "busy_timeout(1000)", "trusted_schema(OFF)"}}
	if mode == "rw" {
		params.Set("_txlock", "immediate")
	}
	u := url.URL{Scheme: "file", Path: path, RawQuery: params.Encode()}
	db, err := sql.Open("sqlite", u.String())
	if err == nil {
		db.SetMaxOpenConns(1)
	}
	return db, err
}

const definitions = `SELECT json_group_array(json_array(type,name,tbl_name,sql) ORDER BY type,name) FROM sqlite_schema`

var reference = sync.OnceValues(func() (schema string, err error) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		return "", err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	db.SetMaxOpenConns(1)
	if _, err = db.Exec(ddl + `INSERT INTO documents_fts(body) VALUES('свежесть данных');`); err != nil {
		return "", err
	}
	var n int
	if err = db.QueryRow(`SELECT count(*) FROM documents_fts WHERE documents_fts MATCH '"свежесть данных"'`).Scan(&n); err != nil || n != 1 {
		return "", ErrUnavailable
	}
	err = db.QueryRow(definitions).Scan(&schema)
	return schema, err
})

func validate(ctx context.Context, db store.Queryer, binding string) error {
	want, err := reference()
	if err != nil {
		return ErrUnavailable
	}
	var got string
	if err = db.QueryRowContext(ctx, definitions).Scan(&got); err != nil {
		if store.IsBusy(err) {
			return ErrBusy
		}
		return ErrDamaged
	}
	if got != want {
		return ErrIncompatible
	}
	var ok bool
	err = db.QueryRowContext(ctx, `SELECT application_id=1095521107 AND journal_mode='delete' AND EXISTS(SELECT 1 FROM index_meta WHERE id=1 AND binding=? AND format=?) FROM pragma_application_id,pragma_journal_mode`, binding, format).Scan(&ok)
	if err != nil {
		return err
	}
	if !ok {
		return ErrIncompatible
	}
	return nil
}

// Opening a foreign WAL database, even mode=ro, may create -wal and -shm.
// Closing any separate descriptor drops the process's POSIX locks, so check
// the header only before the first SQLite connection to each file.
var (
	headerMu  sync.Mutex
	openFiles = make(map[[2]uint64]int)
)

func acquire(path string) (func(), error) {
	headerMu.Lock()
	defer headerMu.Unlock()
	st, err := private(path)
	if err != nil {
		return nil, err
	}
	key := [2]uint64{uint64(st.Dev), st.Ino}
	if openFiles[key] == 0 {
		f, err := os.OpenFile(path, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
		if err != nil {
			return nil, err
		}
		defer func() { _ = f.Close() }()
		var actual unix.Stat_t
		var header [20]byte
		if unix.Fstat(int(f.Fd()), &actual) != nil || actual.Ino != st.Ino || actual.Dev != st.Dev {
			return nil, ErrIncompatible
		}
		if _, err = f.ReadAt(header[:], 0); err != nil || string(header[:16]) != "SQLite format 3\x00" {
			return nil, ErrDamaged
		}
		if header[18] != 1 || header[19] != 1 {
			return nil, ErrIncompatible
		}
	}
	openFiles[key]++
	return func() {
		headerMu.Lock()
		defer headerMu.Unlock()
		openFiles[key]--
		if openFiles[key] == 0 {
			delete(openFiles, key)
		}
	}, nil
}

func private(path string) (unix.Stat_t, error) {
	var st unix.Stat_t
	err := unix.Lstat(path, &st)
	if err == nil && (int(st.Uid) != os.Geteuid() || st.Nlink != 1 || st.Mode != unix.S_IFREG|0600) {
		err = ErrIncompatible
	}
	return st, err
}

func checkSidecars(path string, reading bool) error {
	for _, suffix := range []string{"-journal", "-wal", "-shm"} {
		_, err := private(path + suffix)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil || suffix != "-journal" || !reading {
			return ErrDamaged
		}
		// Only an active writer may have a rollback journal. Never recover one in a GET.
		writer, err := lock(context.Background(), filepath.Join(filepath.Dir(path), writerName), false, unix.LOCK_SH|unix.LOCK_NB)
		if errors.Is(err, ErrBusy) {
			continue
		}
		if err != nil {
			return err
		}
		_, err = private(path + suffix)
		if closeErr := writer.Close(); closeErr != nil {
			return closeErr
		}
		if !errors.Is(err, os.ErrNotExist) {
			return ErrDamaged
		}
	}
	return nil
}

// Stable files, never the replaceable database, carry both interprocess locks.
func lock(ctx context.Context, path string, create bool, how int) (*os.File, error) {
	flags := os.O_RDONLY | unix.O_NOFOLLOW | unix.O_NONBLOCK
	if create {
		flags |= os.O_CREATE
	}
	f, err := os.OpenFile(path, flags, 0600)
	if err != nil {
		return nil, ErrUnavailable
	}
	st, err := private(path)
	var actual unix.Stat_t
	if err != nil || st.Size != 0 || unix.Fstat(int(f.Fd()), &actual) != nil || actual.Ino != st.Ino || actual.Dev != st.Dev {
		_ = f.Close()
		return nil, ErrIncompatible
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		err = unix.Flock(int(f.Fd()), how|unix.LOCK_NB)
		if err == nil {
			return f, nil
		}
		if !errors.Is(err, unix.EWOULDBLOCK) {
			_ = f.Close()
			return nil, ErrUnavailable
		}
		if how&unix.LOCK_NB != 0 || time.Now().After(deadline) {
			_ = f.Close()
			return nil, ErrBusy
		}
		select {
		case <-ctx.Done():
			_ = f.Close()
			return nil, ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func existing(dir string) error {
	st, err := private(filepath.Join(dir, indexName))
	if errors.Is(err, os.ErrNotExist) {
		for _, name := range []string{writerName, generationName} {
			if _, err = private(filepath.Join(dir, name)); !errors.Is(err, os.ErrNotExist) {
				return ErrUnavailable
			}
		}
		if err = checkSidecars(filepath.Join(dir, indexName), false); err != nil {
			return err
		}
		return ErrMissing
	}
	if err != nil || st.Size == 0 {
		return ErrDamaged
	}
	return nil
}

func readIndex(ctx context.Context, s *store.Store, fn func(*sql.Tx) error) error {
	binding, err := s.SearchBinding()
	if err != nil {
		return ErrUnavailable
	}
	if err = existing(s.Dir); err != nil {
		return err
	}
	if st, err := private(filepath.Join(s.Dir, writerName)); err != nil || st.Size != 0 {
		return ErrUnavailable
	}
	guard, err := lock(ctx, filepath.Join(s.Dir, generationName), false, unix.LOCK_SH)
	if err != nil {
		return err
	}
	defer func() { _ = guard.Close() }()
	path := filepath.Join(s.Dir, indexName)
	if err = checkSidecars(path, true); err != nil {
		return err
	}
	release, err := acquire(path)
	if err != nil {
		return err
	}
	defer release()
	db, err := connect(path, "ro")
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err = validate(ctx, tx, binding); err != nil {
		return err
	}
	return fn(tx)
}

// inspect never opens an unrecognized file for writing, even during explicit recovery.
func inspect(ctx context.Context, path, binding string, ids map[string]bool) error {
	if err := checkSidecars(path, false); err != nil {
		return err
	}
	release, err := acquire(path)
	if err != nil {
		return err
	}
	defer release()
	db, err := connect(path, "ro")
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	if err = validate(ctx, db, binding); err != nil {
		return err
	}
	if ids == nil {
		return nil
	}
	rows, err := db.QueryContext(ctx, `SELECT article_id FROM documents`)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			return err
		}
		ids[id] = true
	}
	return rows.Err()
}

func verify(ctx context.Context, db *sql.DB) error {
	var ok bool
	err := db.QueryRowContext(ctx, `SELECT (SELECT integrity_check FROM pragma_integrity_check)='ok'
 AND NOT EXISTS(SELECT 1 FROM pragma_foreign_key_check)
 AND NOT EXISTS(SELECT rowid FROM documents_fts EXCEPT SELECT seq FROM documents)
 AND NOT EXISTS(SELECT seq FROM documents EXCEPT SELECT rowid FROM documents_fts)
 AND NOT EXISTS(SELECT article_id FROM documents EXCEPT SELECT article_id FROM blocks)
 AND NOT EXISTS(SELECT 1 FROM blocks JOIN documents USING(article_id) WHERE end>runes)
 AND NOT EXISTS(SELECT 1 FROM (SELECT block_no,row_number() OVER w AS n,start,lag(end) OVER w AS prev FROM blocks WINDOW w AS (PARTITION BY article_id ORDER BY block_no)) WHERE n!=block_no OR start<prev)`).Scan(&ok)
	if err != nil {
		return err
	}
	if !ok {
		return ErrDamaged
	}
	if _, err = db.ExecContext(ctx, `INSERT INTO documents_fts(documents_fts) VALUES('integrity-check'); CREATE VIRTUAL TABLE temp.words USING fts5vocab(main,documents_fts,'row')`); err != nil {
		return err
	}
	var word string
	err = db.QueryRowContext(ctx, `SELECT term FROM words LIMIT 1`).Scan(&word)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if err = db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM documents_fts WHERE documents_fts MATCH ?)`, literal(word)).Scan(&ok); err != nil {
		return err
	}
	if !ok {
		return ErrDamaged
	}
	return nil
}

func build(ctx context.Context, s *store.Store, path, binding string) (p Report, err error) {
	db, err := connect(path, "rw")
	if err != nil {
		return p, err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	if _, err = db.ExecContext(ctx, ddl); err != nil {
		return p, err
	}
	if _, err = db.ExecContext(ctx, `INSERT INTO index_meta(id,binding,format,generation) VALUES(1,?,?,?)`, binding, format, rand.Text()); err != nil {
		return p, err
	}
	p, err = reconcile(ctx, s, db, nil)
	if err != nil {
		return p, err
	}
	return p, verify(ctx, db)
}

func rebuild(ctx context.Context, s *store.Store) (p Report, err error) {
	binding, err := s.SearchBinding()
	if err != nil {
		return p, ErrUnavailable
	}
	path := filepath.Join(s.Dir, indexName)
	if _, err = private(filepath.Join(s.Dir, writerName)); errors.Is(err, os.ErrNotExist) {
		// Avoid leaving a new lock file alongside an unrecognized database.
		if err = inspect(ctx, path, binding, nil); err != nil && !errors.Is(err, os.ErrNotExist) {
			return p, err
		}
	}
	w, err := lock(ctx, filepath.Join(s.Dir, writerName), true, unix.LOCK_EX|unix.LOCK_NB)
	if err != nil {
		return p, err
	}
	defer func() { err = errors.Join(err, w.Close()) }()
	if err = inspect(ctx, path, binding, nil); err != nil && !errors.Is(err, os.ErrNotExist) {
		return p, err
	}
	gpath := filepath.Join(s.Dir, generationName)
	g, err := lock(ctx, gpath, true, unix.LOCK_SH)
	if err != nil {
		return p, err
	}
	if err = g.Close(); err != nil {
		return p, err
	}
	tmp, err := os.CreateTemp(s.Dir, ".search-*")
	if err != nil {
		return p, err
	}
	defer func() { _ = tmp.Close() }()
	original, err := tmp.Stat()
	if err != nil {
		return p, err
	}
	defer func() {
		if file, statErr := os.Lstat(tmp.Name()); statErr == nil && os.SameFile(file, original) {
			err = errors.Join(err, os.Remove(tmp.Name()))
		}
	}()
	p, err = build(ctx, s, tmp.Name(), binding)
	if err != nil {
		return p, err
	}
	g, err = lock(ctx, gpath, false, unix.LOCK_EX)
	if err != nil {
		return p, err
	}
	defer func() { err = errors.Join(err, g.Close()) }()
	current, err := s.SearchBinding()
	if err != nil || current != binding {
		return p, ErrIncompatible
	}
	var prior, next map[string]bool
	if p.partial() {
		prior = make(map[string]bool)
		next = make(map[string]bool)
	}
	if err = inspect(ctx, path, binding, prior); err != nil && !errors.Is(err, os.ErrNotExist) {
		return p, err
	}
	if err = inspect(ctx, tmp.Name(), binding, next); err != nil {
		return p, err
	}
	// A new document must not mask loss of every previously indexed article.
	if len(prior) > 0 {
		retained := false
		for id := range prior {
			if next[id] {
				retained = true
				break
			}
		}
		if !retained {
			return p, ErrPartial
		}
	}
	if file, err := os.Lstat(tmp.Name()); err != nil || !os.SameFile(file, original) {
		return p, ErrDamaged
	}
	if err = errors.Join(tmp.Sync(), tmp.Close()); err != nil {
		return p, err
	}
	dir, err := os.Open(s.Dir)
	if err != nil {
		return p, err
	}
	defer func() { err = errors.Join(err, dir.Close()) }()
	if err = ctx.Err(); err != nil {
		return p, err
	}
	if err = os.Rename(tmp.Name(), path); err != nil {
		return p, err
	}
	if err = dir.Sync(); err != nil {
		return p, err
	}
	err = inspect(ctx, path, binding, nil)
	return p, err
}

func safeError(err error) error {
	if err == nil {
		return nil
	}
	if store.IsBusy(err) {
		return ErrBusy
	}
	for _, e := range []error{ErrMissing, ErrBusy, ErrIncompatible, ErrDamaged, ErrUnavailable, ErrPartial, ErrChanged, ErrFile, store.ErrNotFound, store.ErrInvalid, context.Canceled, context.DeadlineExceeded} {
		if errors.Is(err, e) {
			return e
		}
	}
	return ErrUnavailable
}

func outcome(p Report, err error) (string, error) {
	if err != nil {
		err = safeError(err)
		if errors.Is(err, ErrPartial) {
			return "Прежний индекс сохранён. " + p.String(), err
		}
		return fmt.Sprintf("Поиск: %v. Проверьте комплект индекса; для сборки — afterlink search rebuild.", err), err
	}
	if p.partial() {
		return p.String(), ErrPartial
	}
	return p.String(), nil
}

func Rebuild(ctx context.Context, s *store.Store) (string, error) { return outcome(rebuild(ctx, s)) }
