//go:build slice && !pgapp

package store

import (
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	"github.com/jtprogru/afterlink/internal/source"
)

func TestConcurrentAdd(t *testing.T) {
	ctx := t.Context()
	dir := filepath.Join(physicalTemp(t), "library")
	rootOK(t, Init(ctx, dir))
	a, err := source.Resolve("https://habr.com/ru/articles/42/")
	if err != nil {
		t.Fatal(err)
	}
	b, err := source.Resolve("https://habr.com/en/companies/acme/articles/00042?ref=test#section")
	if err != nil {
		t.Fatal(err)
	}
	s, err := Open(ctx, dir, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { rootOK(t, s.Close()) })
	other, err := Open(ctx, dir, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { rootOK(t, other.Close()) })
	if _, err = s.Writer.ExecContext(ctx, `INSERT INTO discoveries(identity,url,first_seen_at,last_seen_at) VALUES(?,?,1,1)`, "article:habr.com:42", a.URL); err != nil {
		t.Fatal(err)
	}
	type result struct {
		id       source.ArticleID
		inserted bool
		err      error
	}
	start := make(chan struct{})
	done := make(chan result, 2)
	for db, address := range map[*Store]source.Address{s: a, other: b} {
		go func() {
			<-start
			id, inserted, err := db.AddArticle(ctx, address, 12)
			done <- result{id, inserted, err}
		}()
	}
	close(start)
	r1, r2 := <-done, <-done
	if r1.err != nil || r2.err != nil || r1.inserted == r2.inserted || r1.id != r2.id || r1.id != a.ArticleID() {
		t.Fatalf("%+v %+v", r1, r2)
	}
	var n int
	if err = s.DB.QueryRowContext(ctx, `SELECT count(*) FROM articles a JOIN discoveries d ON a.id=d.article_id WHERE seq=1 AND status='waiting' AND a.title='' AND a.published_at IS NULL AND a.modified_at IS NULL AND origin='manual' AND NOT EXISTS(SELECT 1 FROM jobs)`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("count=%d: %v", n, err)
	}
	if err = s.Write(ctx, func(tx *sql.Tx) error {
		_, ins, err := AddArticleTx(ctx, tx, b, "inbox", source.Metadata{Title: "не подменять"}, 18)
		if ins {
			t.Error("duplicate inserted")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	a.ExternalKey = "5"
	if _, _, err = s.AddArticle(ctx, a, 20); !errors.Is(err, ErrConflict) {
		t.Errorf("mismatched identity: %v", err)
	}
}

func TestArticleIdentityConflict(t *testing.T) {
	ctx := t.Context()
	dir := filepath.Join(physicalTemp(t), "library")
	rootOK(t, Init(ctx, dir))
	s, err := Open(ctx, dir, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { rootOK(t, s.Close()) })
	a, err := source.Resolve("https://habr.com/ru/articles/42/")
	if err != nil {
		t.Fatal(err)
	}
	b, err := source.Resolve("https://habr.com/ru/articles/43/")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Writer.Exec(`INSERT INTO articles(id,adapter,external_key,url,seq,origin,created_at,updated_at) VALUES(?,?,?,?,1,'manual',1,1)`, b.ArticleID(), a.Adapter, a.ExternalKey, a.URL); err != nil {
		t.Fatal(err)
	}
	c, err := source.Resolve("https://habr.com/ru/articles/44/")
	if err != nil {
		t.Fatal(err)
	}
	if results, err := s.AddArticles(ctx, []source.Address{c, b}, 20); !errors.Is(err, ErrConflict) || results != nil {
		t.Fatalf("expected batch conflict: %v %v", results, err)
	}
	if _, inserted, err := s.AddArticle(ctx, c, 21); err != nil || !inserted {
		t.Fatalf("first insert was not rolled back: %v %v", inserted, err)
	}
	for _, addr := range []source.Address{a, b} {
		if _, _, err = s.AddArticle(ctx, addr, 20); !errors.Is(err, ErrConflict) {
			t.Errorf("expected conflict: %v", err)
		}
	}
}
