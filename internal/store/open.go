//go:build !pgapp

package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

const applicationID = 0x414c4e4b // ALNK

func IsBusy(err error) bool {
	e, ok := errors.AsType[*sqlite.Error](err)
	return ok && (e.Code()&0xff == sqlite3.SQLITE_BUSY || e.Code()&0xff == sqlite3.SQLITE_LOCKED)
}

type boundConnector struct {
	driver.Connector
	binding rootBinding
}

func (c boundConnector) Connect(ctx context.Context) (driver.Conn, error) {
	if err := c.binding.check(); err != nil {
		return nil, err
	}
	conn, err := c.Connector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	if err := c.binding.check(); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return conn, nil
}

func (b rootBinding) database(mode string) (*sql.DB, error) {
	params := url.Values{"mode": {mode}, "_pragma": {"busy_timeout(1000)", "foreign_keys(ON)", "synchronous(FULL)"}}
	if mode == "rw" {
		params.Set("_txlock", "immediate")
	}
	u := url.URL{Scheme: "file", Path: filepath.Join(b.dir, databaseName), RawQuery: params.Encode()}
	connector, err := sqlite.NewConnector(u.String())
	if err != nil {
		return nil, err
	}
	db := sql.OpenDB(boundConnector{connector, b})
	if mode == "rw" {
		db.SetMaxOpenConns(1)
	}
	return db, nil
}

func Init(ctx context.Context, dir string) (err error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	root, err := openRoot(dir, true)
	if err != nil {
		return fmt.Errorf("каталог библиотеки: %w", err)
	}
	defer func() { err = errors.Join(err, root.Close()) }()
	if err := root.prepare(); err != nil {
		return err
	}
	id := rand.Text()
	if err := root.createDatabase(ctx, id); err != nil {
		return fmt.Errorf("создание библиотеки: %w", err)
	}
	return root.publish(id)
}

func (b rootBinding) createDatabase(ctx context.Context, id string) (err error) {
	db, err := b.database("rw")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	s := Store{Writer: db, binding: b}
	err = s.Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, schema); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA application_id=%d", applicationID)); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO library_meta(instance_id) VALUES (?)`, id)
		return err
	})
	if err != nil {
		return err
	}
	return validateDatabase(ctx, db, id, true)
}

func Open(ctx context.Context, dir string, readOnly bool) (*Store, error) {
	root, err := openRoot(dir, false)
	if err != nil {
		return nil, fmt.Errorf("каталог библиотеки: %w", err)
	}
	defer func() { _ = root.Close() }()
	id, err := root.instanceID()
	if err != nil {
		return nil, fmt.Errorf("библиотека не готова: %w", err)
	}
	release, err := root.acquire()
	if err != nil {
		return nil, fmt.Errorf("проверка файла библиотеки: %w", err)
	}
	s := &Store{Dir: root.Name(), InstanceID: id, binding: root.rootBinding, release: release}
	s.DB, err = root.database("ro")
	if err != nil {
		_ = s.Close()
		return nil, err
	}
	db := s.DB
	if !readOnly {
		// Восстановление горячего журнала при первом чтении требует прав записи.
		s.Writer, err = root.database("rw")
		if err != nil {
			_ = s.Close()
			return nil, err
		}
		db = s.Writer
	}
	if err := validateDatabase(ctx, db, id, false); err != nil {
		_ = s.Close()
		return nil, fmt.Errorf("проверка библиотеки: %w", err)
	}
	return s, nil
}

func validateDatabase(ctx context.Context, db *sql.DB, id string, creating bool) (err error) {
	ref, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, ref.Close()) }()
	ref.SetMaxOpenConns(1)
	if _, err := ref.ExecContext(ctx, schema); err != nil {
		return err
	}
	const definitions = `SELECT json_group_array(json_array(type,name,tbl_name,sql) ORDER BY type,name) FROM sqlite_schema`
	var want, got string
	if err := ref.QueryRowContext(ctx, definitions).Scan(&want); err != nil {
		return err
	}
	if err := db.QueryRowContext(ctx, definitions).Scan(&got); err != nil {
		return err
	}
	if got != want {
		return errors.New("неизвестная схема библиотеки")
	}
	var valid bool
	if err := db.QueryRowContext(ctx, `SELECT application_id=? AND journal_mode='delete'
		AND (SELECT count(*)=1 AND min(instance_id)=? FROM library_meta)
		FROM pragma_application_id, pragma_journal_mode`, applicationID, id).Scan(&valid); err != nil {
		return err
	}
	if !valid {
		return errors.New("не совпадает формат или идентификатор библиотеки")
	}
	if err := db.QueryRowContext(ctx, `SELECT (SELECT integrity_check FROM pragma_integrity_check)='ok'
		AND NOT EXISTS (SELECT 1 FROM pragma_foreign_key_check)`).Scan(&valid); err != nil {
		return err
	}
	if !valid {
		return errors.New("нарушена целостность библиотеки")
	}
	if creating {
		if _, err := ref.ExecContext(ctx, `CREATE VIRTUAL TABLE probe USING fts5(body); INSERT INTO probe VALUES('свежесть данных')`); err != nil {
			return fmt.Errorf("проверка FTS5: %w", err)
		}
		if err := ref.QueryRowContext(ctx, `SELECT count(*)=1 FROM probe WHERE probe MATCH '"свежесть данных"'`).Scan(&valid); err != nil {
			return fmt.Errorf("проверка FTS5: %w", err)
		}
		if !valid {
			return errors.New("FTS5 не нашёл контрольную фразу")
		}
	}
	return nil
}
