//go:build slice

package migrate

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jtprogru/afterlink/internal/archive"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

func sourceDir(t *testing.T) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "private-source")
	if err := store.Init(t.Context(), dir); err != nil {
		t.Fatal(err)
	}
	return dir
}

func rejectSource(t *testing.T, dir string) {
	t.Helper()
	got, err := CheckSource(t.Context(), dir)
	if err == nil || got != (Summary{}) || strings.Contains(err.Error(), "private-source") || strings.Contains(err.Error(), "habr.com") {
		t.Fatalf("небезопасный результат проверки: %+v, %v", got, err)
	}
}

func TestCheckSourceFormat(t *testing.T) {
	ctx := t.Context()
	dir := sourceDir(t)
	if got, err := CheckSource(ctx, dir); err != nil || got != (Summary{}) {
		t.Fatal(got, err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := CheckSource(cancelled, dir); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	rejectSource(t, filepath.Join(dir, "missing-private-source"))
	journal := filepath.Join(dir, "afterlink.sqlite3-journal")
	if err := os.WriteFile(journal, nil, 0600); err != nil {
		t.Fatal(err)
	}
	rejectSource(t, dir)
	if _, err := os.Stat(journal); err != nil {
		t.Fatal(err)
	}
	const insert = `INSERT INTO articles(seq,origin,created_at,updated_at,adapter,external_key,id,url)
		VALUES(1,'manual',1,1,'habr.com','42',`
	const id42 = `'a23f9f9bad78e2ac1d59ee8a98e38c532b4811b7a6df73296e6944621bb22a52'`
	for name, query := range map[string]string{
		"DDL": `CREATE TABLE extra(id INTEGER)`,
		"FK":  `PRAGMA foreign_keys=OFF; INSERT INTO source_scopes VALUES(1,'habr.com','/')`,
		"ID":  insert + `lower(hex(zeroblob(32))),'https://habr.com/ru/articles/42/')`,
		"URL": insert + id42 + `,'https://habr.com/ru/articles/43/')`,
		"descriptor": insert + id42 + `,'https://habr.com/ru/articles/42/');
			INSERT INTO artifacts(article_id,kind,key,size,sha256) SELECT id,'md','../private-source',1,id FROM articles`,
	} {
		t.Run(name, func(t *testing.T) {
			dir := sourceDir(t)
			s, err := store.Open(ctx, dir, false)
			if err != nil {
				t.Fatal(err)
			}
			_, err = s.Writer.ExecContext(ctx, query)
			if err := errors.Join(err, s.Close()); err != nil {
				t.Fatal(err)
			}
			rejectSource(t, dir)
		})
	}
}

func TestPrepareRejectsUnrepresentableSource(t *testing.T) {
	for name, query := range map[string]string{
		"metadata":      `UPDATE articles SET title='secret'||char(0)`,
		"invalid_utf8":  `UPDATE articles SET author=cast(x'ff' as text)`,
		"label":         `UPDATE articles SET labels='["secret\u0000"]'`,
		"article_error": `UPDATE articles SET error='secret'||char(0)`,
		"job_error":     `UPDATE jobs SET error='secret'||char(0)`,
		"limit":         `INSERT INTO http_limits VALUES('secret'||char(0),100,'spacing')`,
	} {
		t.Run(name, func(t *testing.T) {
			ctx, dir := t.Context(), sourceDir(t)
			s, err := store.Open(ctx, dir, false)
			if err != nil {
				t.Fatal(err)
			}
			addr, _ := source.Resolve("https://habr.com/ru/articles/42/")
			id, _, err := s.AddArticle(ctx, addr, 1)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.Enqueue(ctx, id, "process", 0, 0, 2); err != nil {
				t.Fatal(err)
			}
			_, err = s.Writer.ExecContext(ctx, query)
			if err = errors.Join(err, s.Close()); err != nil {
				t.Fatal(err)
			}
			if p, err := Prepare(ctx, dir); p != nil || err == nil || strings.Contains(err.Error(), "secret") {
				t.Fatal("проба не отклонила несовместимые данные безопасно")
			}
		})
	}
}

func TestCheckSourceRegisteredObjects(t *testing.T) {
	ctx, dir := t.Context(), sourceDir(t)
	s, err := store.Open(ctx, dir, false)
	if err != nil {
		t.Fatal(err)
	}
	addr := source.Address{Adapter: "habr.com", ExternalKey: "42", URL: "https://habr.com/ru/articles/42/"}
	id, _, err := s.AddArticle(ctx, addr, 1)
	if err != nil {
		t.Fatal(err)
	}
	var objects []store.Artifact
	want := Summary{Articles: 1, Snapshots: 2}
	for _, obj := range []struct{ kind, origin, data string }{
		{"html", "auto", "old"}, {"html", "manual", "new"}, {"md", "", "# new"},
		{"img", "", "GIF89a..."}, {"html", "auto", "checkpoint"}, {"md", "", "unreferenced"},
	} {
		a, err := archive.Put(ctx, dir, id, obj.kind, obj.origin, []byte(obj.data))
		if err != nil {
			t.Fatal(err)
		}
		objects = append(objects, a)
		want.Objects++
		want.Bytes += int64(len(obj.data))
	}
	untracked, err := archive.Put(ctx, dir, id, "md", "", []byte("not registered"))
	if err != nil {
		t.Fatal(err)
	}
	err = s.Write(ctx, func(tx *sql.Tx) error {
		for _, a := range objects {
			if _, err := store.InsertArtifact(ctx, tx, a); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO batches(kind,created_at) VALUES('single',1);
			INSERT INTO jobs(article_id,batch_id,operation,updated_at,html_id) SELECT id,1,'process',1,5 FROM articles;
			INSERT INTO snapshots(article_id,html_id,md_id,created_at,job_id,metadata) SELECT id,1,NULL,1,1,'{}' FROM articles;
			INSERT INTO snapshots(article_id,html_id,md_id,created_at,job_id,metadata) SELECT id,2,3,2,1,'{}' FROM articles;
			INSERT INTO images SELECT id,2,id,4,'image/gif' FROM articles;
			UPDATE articles SET current_snapshot_id=2,status='saved'`)
		return err
	})
	if err := errors.Join(err, s.Close()); err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(dir, "afterlink.sqlite3")
	before, err := os.ReadFile(db)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := CheckSource(ctx, dir); err != nil || got != want {
		t.Fatal(got, err)
	}
	for _, a := range objects {
		path := filepath.Join(dir, a.Key)
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, bytes.Repeat([]byte("X"), len(data)), 0600); err != nil {
			t.Fatal(err)
		}
		rejectSource(t, dir)
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	orphan := filepath.Join(dir, objects[5].Key)
	if err := os.Truncate(orphan, 1); err != nil {
		t.Fatal(err)
	}
	rejectSource(t, dir)
	if err := os.Remove(orphan); err != nil {
		t.Fatal(err)
	}
	rejectSource(t, dir)
	if after, err := os.ReadFile(db); err != nil || !bytes.Equal(before, after) {
		t.Fatal("изменена исходная БД", err)
	}
	if data, err := os.ReadFile(filepath.Join(dir, untracked.Key)); err != nil || string(data) != "not registered" {
		t.Fatal("изменён незарегистрированный файл", err)
	}
}
