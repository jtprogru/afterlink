package store

import (
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5/pgconn"
)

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

func IsBusy(err error) bool {
	e, ok := errors.AsType[*pgconn.PgError](err)
	return ok && (e.Code == "55P03" || e.Code == "40P01") // lock_not_available, deadlock_detected
}
