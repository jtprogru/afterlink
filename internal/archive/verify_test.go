//go:build slice && !pgapp

package archive

import (
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jtprogru/afterlink/internal/store"
)

func TestVerify(t *testing.T) {
	ctx, dir := t.Context(), tempDir(t)
	if err := store.Init(ctx, dir); err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(ctx, dir, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	old := put(t, dir, "html", "auto", "<p>A</p>")
	h := put(t, dir, "html", "manual", "<p>B</p>")
	md := put(t, dir, "md", "", "# B")
	img := put(t, dir, "img", "", "GIF89a...")
	checkpoint := put(t, dir, "html", "auto", "<p>C</p>")
	err = s.Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO articles(id,adapter,external_key,url,seq,origin,created_at,updated_at) VALUES(?,'habr.com','42','https://habr.com/ru/articles/42/',1,'manual',1,1)`, testID); err != nil {
			return err
		}
		for _, a := range []*store.Artifact{&old, &h, &md, &img, &checkpoint} {
			var err error
			a.ID, err = store.InsertArtifact(ctx, tx, *a)
			if err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO batches(kind,created_at) VALUES('single',1)`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO jobs(article_id,batch_id,operation,updated_at,html_id,state) VALUES(?,1,'process',1,NULL,'succeeded'),(?,1,'refresh',2,?,'failed')`, testID, testID, checkpoint.ID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO snapshots(article_id,html_id,md_id,created_at,job_id,metadata) VALUES(?,?,NULL,1,1,'{}'),(?,?,?,2,1,'{}')`, testID, old.ID, testID, h.ID, md.ID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO images(article_id,html_id,url_hash,img_id,mime) VALUES(?,?,?,?,'image/gif')`, testID, h.ID, strings.Repeat("a", 64), img.ID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE articles SET current_snapshot_id=2,status='saved' WHERE id=?`, testID)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	verify := func(status string, problems int) {
		t.Helper()
		report, err := Verify(ctx, s)
		if (err == nil) != (problems == 0) || !strings.Contains(report, "Проверено: 1") || !strings.Contains(report, "История: 1") || !strings.Contains(report, "Контрольные точки: 1") || !strings.Contains(report, "Иллюстрации: 1") || strings.Count(report, string(testID)) != problems {
			t.Fatal(report, err)
		}
		var got string
		if err := s.DB.QueryRowContext(ctx, `SELECT status FROM articles WHERE id=?`, testID).Scan(&got); err != nil || got != status {
			t.Fatal(got, err)
		}
	}
	verify("saved", 0)
	for i, a := range []store.Artifact{old, checkpoint, img} {
		if err := os.Remove(filepath.Join(dir, a.Key)); err != nil {
			t.Fatal(err)
		}
		verify("saved", i+1)
	}
	// Simulate a publication between collecting references and checking the old HTML.
	stale := []reference{{article: testID, kind: "текущая версия", id: 1, detail: "html"}}
	if report, err := verifyReferences(ctx, s, stale); err == nil || !strings.Contains(report, "История: 1") || !strings.Contains(report, "Проверено: 1") {
		t.Fatal(report, err)
	}
	if err := os.WriteFile(filepath.Join(dir, md.Key), []byte("# X"), 0600); err != nil {
		t.Fatal(err)
	}
	if data, err := ReadVerified(ctx, dir, md); err == nil || data != nil {
		t.Fatal("выдан повреждённый текст")
	}
	var status string
	if err := s.DB.QueryRowContext(ctx, `SELECT status FROM articles WHERE id=?`, testID).Scan(&status); err != nil || status != "saved" {
		t.Fatal(status, err)
	}
	if report, err := verifyReferences(ctx, s, stale); err == nil || !strings.Contains(report, "Проблем: 2") {
		t.Fatal(report, err)
	}
	verify("check", 4)
	if data, err := ReadVerified(ctx, dir, h); err != nil || string(data) != "<p>B</p>" {
		t.Fatal(string(data), err)
	}
	if err := os.WriteFile(filepath.Join(dir, md.Key), []byte("# B"), 0600); err != nil {
		t.Fatal(err)
	}
	verify("check", 4)
	if _, err := s.Writer.ExecContext(ctx, `INSERT INTO articles(id,adapter,external_key,url,seq,origin,created_at,updated_at) VALUES(?,'habr.com','43','https://habr.com/ru/articles/43/',2,'manual',1,1)`, strings.Repeat("a", 64)); err != nil {
		t.Fatal(err)
	}
	if report, err := Verify(ctx, s); err == nil || !strings.Contains(report, strings.Repeat("a", 64)) {
		t.Fatal(report, err)
	}
}
