package store

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"time"
)

//go:embed schema.sql
var schema string

const databaseName = "afterlink.sqlite3"

var (
	ErrCleanupPending  = errors.New("удаление файлов не подтверждено")
	ErrConflict        = errors.New("состояние изменилось")
	ErrInvalid         = errors.New("некорректные данные")
	ErrNotFound        = errors.New("не найдено")
	ErrLease           = errors.New("право на выполнение утрачено")
	ErrBinding         = errors.New("не совпадает идентификатор или версия библиотеки")
	ErrUpgradeRequired = fmt.Errorf("требуется отдельное обновление библиотеки со схемы 10 или 11, см. docs/docker.md: %w", ErrBinding)
	ErrDatabase        = errors.New("база данных недоступна или схема не установлена")
	ErrBucket          = errors.New("не удалось проверить хранилище файлов")
)

type Queryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// Next closes exhausted rows and Err reports failures; this also handles early returns.
func closeRows(rows *sql.Rows) { _ = rows.Close() }

type Store struct {
	DB, Writer      *sql.DB
	Dir, InstanceID string
	binding         rootBinding
	release         func()
}

func (s *Store) Close() error {
	var err error
	if s.Writer != nil {
		err = s.Writer.Close()
	}
	if s.DB != nil {
		err = errors.Join(err, s.DB.Close())
	}
	if s.release != nil {
		s.release()
	}
	return err
}

func (s *Store) Write(ctx context.Context, fn func(*sql.Tx) error) error {
	if s.Writer == nil {
		return errors.New("библиотека открыта только для чтения")
	}
	if err := s.binding.check(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	tx, err := s.Writer.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}
