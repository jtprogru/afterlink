//go:build pgapp

package store

import (
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestIsBusyPostgres(t *testing.T) {
	for _, code := range []string{"55P03", "40P01"} {
		if !IsBusy(fmt.Errorf("write: %w", &pgconn.PgError{Code: code})) {
			t.Errorf("не распознана блокировка %s", code)
		}
	}
	if IsBusy(nil) || IsBusy(errors.New("55P03")) || IsBusy(&pgconn.PgError{Code: "23505"}) {
		t.Error("ошибка без блокировки признана блокировкой")
	}
}
