//go:build pgapp

package store

import (
	"errors"

	"github.com/jackc/pgx/v5/pgconn"
)

func IsBusy(err error) bool {
	e, ok := errors.AsType[*pgconn.PgError](err)
	return ok && (e.Code == "55P03" || e.Code == "40P01") // lock_not_available, deadlock_detected
}
