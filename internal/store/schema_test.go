//go:build slice && !pgapp

package store

import (
	"database/sql"
	"os"
	"strings"
	"testing"
)

func TestSchemaConstraints(t *testing.T) {
	ddl, err := os.ReadFile("schema.sql")
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { rootOK(t, db.Close()) })
	db.SetMaxOpenConns(1)
	if _, err = db.Exec("PRAGMA foreign_keys=ON;" + string(ddl)); err != nil {
		t.Fatal(err)
	}
	a, b := strings.Repeat("a", 64), strings.Repeat("b", 64)
	insert := `INSERT INTO articles(id,adapter,external_key,url,seq,origin,created_at,updated_at) VALUES(?,'example.org',?,'https://example.org/',?,'manual',1,1)`
	for i, id := range []string{a, b} {
		if _, err = db.Exec(insert, id, id, i+1); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"42", strings.ToUpper(a), a + "a", a[:63] + "\x00", a[:63] + "я"} {
		if _, err = db.Exec(insert, id, id, 3); err == nil {
			t.Fatal("accepted invalid article ID")
		}
	}
	if _, err = db.Exec(`INSERT INTO batches(kind,state,created_at) VALUES('single','active',1); INSERT INTO jobs(article_id,batch_id,operation,updated_at) SELECT id,1,'process',1 FROM articles WHERE seq=1`); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{`INSERT INTO jobs(article_id,batch_id,operation,updated_at) SELECT id,1,'process',1 FROM articles WHERE seq=1`, `UPDATE jobs SET state='running'`, `UPDATE articles SET current_snapshot_id=42`, `UPDATE articles SET id=lower(hex(randomblob(32))) WHERE seq=2`} {
		if _, err = db.Exec(q); err == nil {
			t.Fatal("accepted", q)
		}
	}
	var n int
	if err = db.QueryRow(`SELECT count(*) FROM library WHERE busy AND NOT has_error AND retry_id=0`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("projection count=%d, error %v", n, err)
	}
}
