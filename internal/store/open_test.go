//go:build slice && !pgapp

package store

import (
	"database/sql"
	"testing"

	_ "modernc.org/sqlite"
)

func TestFTS5Support(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { rootOK(t, db.Close()) })
	db.SetMaxOpenConns(1)
	if _, err = db.Exec(`CREATE VIRTUAL TABLE docs USING fts5(body); INSERT INTO docs(rowid,body) VALUES(1,'свежесть данных')`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		query string
		want  int
	}{{`"свежесть данных"`, 1}, {`свежесть`, 0}, {`версия`, 1}} {
		var count int
		var version string
		if err := db.QueryRow(`SELECT sqlite_version(),count(*) FROM docs WHERE docs MATCH ?`, tc.query).Scan(&version, &count); err != nil || count != tc.want {
			t.Fatalf("MATCH %s: %d, want %d: %v", tc.query, count, tc.want, err)
		}
		t.Logf("SQLite %s MATCH %s: %d", version, tc.query, count)
		if tc.want == 1 {
			if _, err = db.Exec(`UPDATE docs SET body='новая версия' WHERE rowid=1`); err != nil {
				t.Fatal(err)
			}
		}
	}
}
