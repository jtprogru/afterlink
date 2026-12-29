//go:build slice && !pgapp

package store

import (
	"database/sql"
	"path/filepath"
	"testing"
)

func TestLimitsHTTP(t *testing.T) {
	ctx := t.Context()
	dir := filepath.Join(physicalTemp(t), "db")
	rootOK(t, Init(ctx, dir))
	open := func() *Store { s, err := Open(ctx, dir, false); rootOK(t, err); return s }
	s := open()
	habr := []string{"habr.com"}
	reserve := func(s *Store, now int64, keys []string) (int64, error) {
		var until int64
		err := s.Write(ctx, func(tx *sql.Tx) error {
			var err error
			until, err = ReserveHTTPTx(ctx, tx, keys, now, now+4200)
			return err
		})
		return until, err
	}
	check := func(key, reason string, want int64) {
		t.Helper()
		var got int64
		var why string
		rootOK(t, s.DB.QueryRow(`SELECT until,reason FROM http_limits WHERE key=?`, key).Scan(&got, &why))
		if got != want || why != reason {
			t.Fatal(key, got, why)
		}
	}
	extend := func(until int64) {
		rootOK(t, s.Write(ctx, func(tx *sql.Tx) error { return ExtendHTTPTx(ctx, tx, habr, until) }))
	}
	if got, err := reserve(s, 100000, habr); err != nil || got != 0 {
		t.Fatal(got, err)
	}
	extend(103000)
	check("habr.com", "spacing", 104200)
	extend(104200)
	check("habr.com", "rate_limit", 104200)
	extend(700000)
	extend(120000)
	rootOK(t, s.Close())
	s = open()
	t.Cleanup(func() { rootOK(t, s.Close()) })
	check("habr.com", "rate_limit", 700000)
	if got, err := reserve(s, 100000, []string{"medium.com", "xakep.ru"}); err != nil || got != 0 {
		t.Fatal(got, err)
	}
	if got, err := reserve(s, 100001, []string{"news.example", "medium.com", "habr.com"}); err != nil || got != 700000 {
		t.Fatal(got, err)
	}
	check("medium.com", "spacing", 104200)
	if got, err := reserve(s, 100001, []string{"news.example"}); err != nil || got != 0 {
		t.Fatal(got, err)
	}
	if got, err := reserve(s, 699900, habr); err != nil || got != 700000 {
		t.Fatal(got, err)
	}
	other := open()
	t.Cleanup(func() { rootOK(t, other.Close()) })
	results := make(chan int64, 2)
	for _, db := range []*Store{s, other} {
		go func() {
			got, err := reserve(db, 700000, habr)
			if err != nil {
				t.Error(err)
			}
			results <- got
		}()
	}
	if a, b := <-results, <-results; min(a, b) != 0 || max(a, b) != 704200 {
		t.Fatal(a, b)
	}
	check("habr.com", "spacing", 704200)
}
