package store

import (
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func physicalTemp(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func rootOK(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func rollbackTestTx(t *testing.T, tx *sql.Tx) {
	t.Helper()
	if err := tx.Rollback(); err != nil && err != sql.ErrTxDone {
		t.Error(err)
	}
}

func rootState(t *testing.T, dir string) map[string]string {
	t.Helper()
	state := make(map[string]string)
	rootOK(t, filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		state[path] = info.Mode().String()
		if info.Mode().IsRegular() {
			data, err := os.ReadFile(path)
			state[path] += string(data)
			return err
		}
		return nil
	}))
	return state
}

func TestCleanInstallEmpty(t *testing.T) {
	for _, existing := range []bool{false, true} {
		dir := filepath.Join(physicalTemp(t), "Новая библиотека ?#% + &mode=rwc")
		if existing {
			rootOK(t, os.Mkdir(dir, 0700))
		}
		rootOK(t, Init(t.Context(), dir))
		before := rootState(t, dir)
		for path, mode := range map[string]fs.FileMode{".": 0700, "objects": 0700, "afterlink.sqlite3": 0600, ".afterlink": 0600} {
			info, err := os.Lstat(filepath.Join(dir, path))
			rootOK(t, err)
			if info.Mode().Perm() != mode {
				t.Fatalf("%s: %v", path, info.Mode())
			}
		}
		if len(before) != 4 {
			t.Fatal("unexpected files at init")
		}
		if err := Init(t.Context(), dir); err == nil {
			t.Fatal("second init succeeded")
		}
		s, err := Open(t.Context(), dir, true)
		rootOK(t, err)
		if s.Writer != nil || s.Dir != dir || s.InstanceID == "" {
			t.Fatal("invalid read-only store")
		}
		if _, err := s.DB.Exec(`DELETE FROM library_meta`); err == nil {
			t.Fatal("read pool allowed writes")
		}
		if err := s.Write(t.Context(), func(*sql.Tx) error { t.Fatal("writer ran"); return nil }); err == nil {
			t.Fatal("read-only store accepted a write")
		}
		rows, err := s.DB.Query(`SELECT name FROM sqlite_schema WHERE type='table' AND name NOT LIKE 'sqlite_%' AND name!='library_meta'`)
		rootOK(t, err)
		for rows.Next() {
			var name string
			var n int
			rootOK(t, rows.Scan(&name))
			rootOK(t, s.DB.QueryRow(`SELECT count(*) FROM "`+name+`"`).Scan(&n))
			if n != 0 {
				t.Fatalf("%s: %d rows at init", name, n)
			}
		}
		rootOK(t, rows.Err())
		rootOK(t, s.Close())
		if !maps.Equal(rootState(t, dir), before) {
			t.Fatal("repeat init or status changed tree")
		}
	}
}

func TestConcurrentInit(t *testing.T) {
	dir := filepath.Join(physicalTemp(t), "new")
	rootOK(t, os.Mkdir(dir, 0700))
	start := make(chan struct{})
	result := make(chan error, 2)
	for range 2 {
		go func() { <-start; result <- Init(t.Context(), dir) }()
	}
	close(start)
	a, b := <-result, <-result
	if (a == nil) == (b == nil) {
		t.Fatalf("expected one winner: %v / %v", a, b)
	}
	s, err := Open(t.Context(), dir, false)
	rootOK(t, err)
	rootOK(t, s.Close())
}

func TestNoImplicitInit(t *testing.T) {
	parent := physicalTemp(t)
	dir := filepath.Join(parent, "missing")
	for _, ro := range []bool{true, false} {
		if _, err := Open(t.Context(), dir, ro); err == nil {
			t.Fatal("opened missing directory")
		}
	}
	if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("implicit init")
	}
	rootOK(t, os.Symlink(parent, filepath.Join(parent, "link")))
	for _, path := range []string{"", "relative", "/", filepath.Join(parent, "link", "new"), parent + "/link/../new", filepath.Join(dir, "new")} {
		if err := Init(t.Context(), path); err == nil {
			t.Fatalf("accepted %q", path)
		}
	}
	if entries, err := os.ReadDir(parent); err != nil || len(entries) != 1 {
		t.Fatalf("changed parent: %v %v", entries, err)
	}
}

func TestForeignRootUntouched(t *testing.T) {
	for _, kind := range []string{"hidden", "public", "foreign", "marker", "interrupted", "appID", "instance", "schema", "wal", "zero", "missing", "objects", "symlink", "hardlink", "journal", "permissions"} {
		t.Run(kind, func(t *testing.T) {
			parent := physicalTemp(t)
			dir := filepath.Join(parent, "new")
			rootOK(t, os.Mkdir(dir, 0700))
			file := filepath.Join(dir, "afterlink.sqlite3")
			marker := filepath.Join(dir, ".afterlink")
			switch kind {
			case "hidden":
				rootOK(t, os.WriteFile(filepath.Join(dir, ".foreign"), []byte("private"), 0600))
			case "public":
				rootOK(t, os.Chmod(dir, 0755))
			case "foreign":
				db, err := sql.Open("sqlite", file)
				rootOK(t, err)
				_, err = db.Exec(`CREATE TABLE foreign_table(x)`)
				rootOK(t, err)
				rootOK(t, db.Close())
			default:
				rootOK(t, Init(t.Context(), dir))
			}
			switch kind {
			case "marker":
				rootOK(t, os.WriteFile(marker, []byte("other"), 0600))
			case "interrupted":
				rootOK(t, os.Link(marker, filepath.Join(dir, ".afterlink-init")))
			case "appID", "instance", "schema", "wal":
				s, err := Open(t.Context(), dir, false)
				rootOK(t, err)
				_, err = s.Writer.Exec(map[string]string{
					"appID":    `PRAGMA application_id=42`,
					"instance": `UPDATE library_meta SET instance_id='foreign'`,
					"schema":   `DROP VIEW library; CREATE VIEW library AS SELECT 1`,
					"wal":      `PRAGMA journal_mode=WAL`,
				}[kind])
				rootOK(t, err)
				rootOK(t, s.Close())
			case "zero":
				rootOK(t, os.Truncate(file, 0))
			case "missing":
				rootOK(t, os.Remove(file))
			case "objects":
				objects := filepath.Join(dir, "objects")
				rootOK(t, os.Remove(objects))
				rootOK(t, os.Symlink(parent, objects))
			case "symlink":
				rootOK(t, os.Rename(file, file+".old"))
				rootOK(t, os.Symlink(file+".old", file))
			case "hardlink":
				rootOK(t, os.Link(file, file+".old"))
			case "journal":
				rootOK(t, os.Symlink(marker, file+"-journal"))
			case "permissions":
				rootOK(t, os.Chmod(file, 0644))
			}
			before := rootState(t, parent)
			for _, ro := range []bool{true, false} {
				if _, err := Open(t.Context(), dir, ro); err == nil {
					t.Fatal("opened invalid root")
				}
				if !maps.Equal(rootState(t, parent), before) {
					t.Fatalf("Open(readOnly=%v) changed tree", ro)
				}
			}
			if err := Init(t.Context(), dir); err == nil || !maps.Equal(rootState(t, parent), before) {
				t.Fatal("accepted or changed invalid root")
			}
		})
	}
}

func TestFailedDDL(t *testing.T) {
	dir := filepath.Join(physicalTemp(t), "broken")
	original := schema
	defer func() { schema = original }()
	schema += "; CREATE TABLE library_meta(invalid)"
	if err := Init(t.Context(), dir); err == nil {
		t.Fatal("accepted broken schema")
	}
	if _, err := os.Lstat(filepath.Join(dir, ".afterlink")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("failed init left a marker")
	}
	u := url.URL{Scheme: "file", Path: filepath.Join(dir, databaseName), RawQuery: "mode=ro"}
	db, err := sql.Open("sqlite", u.String())
	rootOK(t, err)
	t.Cleanup(func() { rootOK(t, db.Close()) })
	var n int
	rootOK(t, db.QueryRow(`SELECT count(*) FROM sqlite_schema`).Scan(&n))
	if n != 0 {
		t.Fatal("failed init left partial schema")
	}
}

func TestBusyPOSIX(t *testing.T) {
	// F_GETLK reports only locks held by *other* processes.
	if os.Getenv("AFTERLINK_TEST_LOCK_FD") == "3" {
		lock := unix.Flock_t{Type: unix.F_WRLCK}
		rootOK(t, unix.FcntlFlock(3, unix.F_GETLK, &lock))
		if lock.Type == unix.F_UNLCK || int(lock.Pid) != os.Getppid() {
			t.Fatal("opening a second handle released the writer lock")
		}
		return
	}
	ctx := t.Context()
	dir := filepath.Join(physicalTemp(t), "db")
	rootOK(t, Init(ctx, dir))
	file, err := os.Open(filepath.Join(dir, "afterlink.sqlite3"))
	rootOK(t, err)
	t.Cleanup(func() { rootOK(t, file.Close()) })
	s, err := Open(ctx, dir, false)
	rootOK(t, err)
	t.Cleanup(func() { rootOK(t, s.Close()) })
	tx, err := s.Writer.BeginTx(ctx, nil)
	rootOK(t, err)
	defer rollbackTestTx(t, tx)
	for range 2 {
		other, err := Open(ctx, dir, true)
		rootOK(t, err)
		rootOK(t, other.Close())
		rootOK(t, other.Close())
	}
	foreign := filepath.Join(physicalTemp(t), "foreign")
	rootOK(t, os.Mkdir(foreign, 0700))
	rootOK(t, os.Link(file.Name(), filepath.Join(foreign, markerName)))
	if other, err := Open(ctx, foreign, true); err == nil {
		rootOK(t, other.Close())
		t.Fatal("accepted database hardlinked as a marker")
	}
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestBusyPOSIX$")
	cmd.Env = append(os.Environ(), "AFTERLINK_TEST_LOCK_FD=3")
	cmd.ExtraFiles = []*os.File{file}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
}

func TestRootReplacement(t *testing.T) {
	for _, kind := range []string{"library", "database", "directory"} {
		t.Run(kind, func(t *testing.T) {
			ctx := t.Context()
			parent := physicalTemp(t)
			dir := filepath.Join(parent, "library")
			other := filepath.Join(parent, "other")
			moved := filepath.Join(parent, "moved")
			rootOK(t, Init(ctx, dir))
			rootOK(t, Init(ctx, other))
			s, err := Open(ctx, dir, false)
			rootOK(t, err)
			t.Cleanup(func() { rootOK(t, s.Close()) })
			reader, err := Open(ctx, dir, true)
			rootOK(t, err)
			rootOK(t, reader.Close())
			if kind == "database" {
				rootOK(t, os.Rename(filepath.Join(dir, databaseName), moved))
				rootOK(t, os.Rename(filepath.Join(other, databaseName), filepath.Join(dir, databaseName)))
			} else {
				rootOK(t, os.Rename(dir, moved))
				rootOK(t, os.Rename(other, dir))
				if kind == "directory" {
					rootOK(t, os.Rename(filepath.Join(moved, databaseName), filepath.Join(dir, databaseName)))
				}
			}
			if r, err := openRoot(dir, false); err == nil {
				rootOK(t, r.Close())
				t.Error("archive opened replacement")
			}
			if err := s.Write(ctx, func(*sql.Tx) error { t.Error("writer callback ran"); return nil }); err == nil {
				t.Error("cached writer accepted replacement")
			}
			for _, db := range []*sql.DB{s.DB, s.Writer} {
				db.SetMaxIdleConns(0)
				var id string
				if err := db.QueryRowContext(ctx, `SELECT instance_id FROM library_meta`).Scan(&id); err == nil {
					t.Error("new connection accepted replacement")
				}
			}
			if kind == "library" {
				if replacement, err := Open(ctx, dir, false); err == nil {
					rootOK(t, replacement.Close())
					t.Error("replacement opened before last handle closed")
				}
				rootOK(t, s.Close())
				replacement, err := Open(ctx, dir, false)
				rootOK(t, err)
				rootOK(t, replacement.Close())
			}
		})
	}
}

func TestBusy(t *testing.T) {
	ctx := t.Context()
	dir := filepath.Join(physicalTemp(t), "db")
	rootOK(t, Init(ctx, dir))
	a, err := Open(ctx, dir, false)
	rootOK(t, err)
	t.Cleanup(func() { rootOK(t, a.Close()) })
	b, err := Open(ctx, dir, false)
	rootOK(t, err)
	t.Cleanup(func() { rootOK(t, b.Close()) })
	for _, s := range []*Store{a, b} {
		if s.Writer.Stats().MaxOpenConnections != 1 || s.InstanceID != a.InstanceID {
			t.Fatal("writer settings or identity mismatch")
		}
		for _, db := range []*sql.DB{s.Writer, s.DB} {
			db.SetMaxIdleConns(0)
			for range 2 {
				var fk, sync, busy int
				var journal string
				rootOK(t, db.QueryRow(`SELECT * FROM pragma_foreign_keys, pragma_synchronous, pragma_busy_timeout, pragma_journal_mode`).Scan(&fk, &sync, &busy, &journal))
				if fk != 1 || sync != 2 || busy != 1000 || journal != "delete" {
					t.Fatalf("pragmas %d %d %d %s", fk, sync, busy, journal)
				}
			}
		}
		var inserted bool
		err = s.Write(ctx, func(tx *sql.Tx) error {
			_, err := tx.Exec(`PRAGMA defer_foreign_keys=ON; INSERT INTO source_scopes(source_id,host,path_prefix) VALUES(1,'example.org','/')`)
			inserted = err == nil
			return err
		})
		if !inserted || err == nil {
			t.Fatalf("expected FK error at commit, inserted=%v: %v", inserted, err)
		}
		var n int
		rootOK(t, s.DB.QueryRow(`SELECT count(*) FROM source_scopes`).Scan(&n))
		if n != 0 {
			t.Fatal("orphan committed")
		}
	}
	tx, err := a.Writer.BeginTx(ctx, nil)
	rootOK(t, err)
	defer rollbackTestTx(t, tx)
	err = b.Write(ctx, func(*sql.Tx) error { t.Fatal("no immediate lock"); return nil })
	if !IsBusy(fmt.Errorf("write: %w", err)) || IsBusy(errors.New("SQLITE_BUSY")) {
		t.Fatalf("busy: %v", err)
	}
	rootOK(t, tx.Rollback())
	err = b.Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.Exec(`DELETE FROM library_meta`); err != nil {
			return err
		}
		return ErrConflict
	})
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("lost error: %v", err)
	}
	var id string
	rootOK(t, a.DB.QueryRow(`SELECT instance_id FROM library_meta`).Scan(&id))
	if id != a.InstanceID {
		t.Fatal("rollback failed")
	}
}
