//go:build slice && !pgapp

package store_test

import (
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jtprogru/afterlink/internal/archive"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

func TestSnapshotHistory(t *testing.T) {
	ctx := t.Context()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir = filepath.Join(dir, "library")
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
	id := source.Address{Adapter: "habr.com", ExternalKey: "42"}.ArticleID()
	other := source.Address{Adapter: "habr.com", ExternalKey: "43"}.ArticleID()
	h, err := archive.Put(ctx, dir, id, "html", "manual", []byte("<p>A</p>"))
	if err != nil {
		t.Fatal(err)
	}
	m, err := archive.Put(ctx, dir, id, "md", "", []byte("# A"))
	if err != nil {
		t.Fatal(err)
	}
	err = s.Write(ctx, func(tx *sql.Tx) error {
		for i, aid := range []source.ArticleID{id, other} {
			if _, err := tx.ExecContext(ctx, `INSERT INTO articles(id,adapter,external_key,url,seq,origin,created_at,updated_at) VALUES(?,'habr.com',?,'https://habr.com/ru/articles/'||?||'/',?,'manual',1,1)`, aid, 42+i, 42+i, i+1); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO batches(kind,created_at) VALUES('single',1)`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO jobs(article_id,batch_id,operation,updated_at) VALUES(?,1,'browser',1)`, id); err != nil {
			return err
		}
		bad := h
		bad.Key = strings.Replace(h.Key, string(id), string(other), 1)
		if _, err := store.InsertArtifact(ctx, tx, bad); !errors.Is(err, store.ErrInvalid) {
			return errors.New("чужой ключ принят")
		}
		var err error
		h.ID, err = store.InsertArtifact(ctx, tx, h)
		if err != nil {
			return err
		}
		m.ID, err = store.InsertArtifact(ctx, tx, m)
		if err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO snapshots(article_id,html_id,md_id,created_at,job_id,metadata) VALUES(?,?,NULL,2,1,'{"Title":"Первая"}'),(?,?,?,2,1,'{"Title":"Пара","Labels":["Go"]}')`, id, h.ID, id, h.ID, m.ID); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE articles SET current_snapshot_id=2,status='saved' WHERE id=?`, id)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.ArtifactByID(ctx, s.DB, other, h.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("чужой файл", err)
	}
	var forged int64
	if err := s.Writer.QueryRowContext(ctx, `INSERT INTO artifacts(article_id,kind,key,size,sha256) VALUES(?,'md','../other.md',1,?) RETURNING id`, id, m.SHA256).Scan(&forged); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ArtifactByID(ctx, s.DB, id, forged); !errors.Is(err, store.ErrInvalid) {
		t.Fatal("принят неверный ключ из базы", err)
	}
	if _, err := store.GetSnapshot(ctx, s.DB, other, 1); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("чужая версия", err)
	}
	if err := s.MarkCorrupt(ctx, id, 1); !errors.Is(err, store.ErrConflict) {
		t.Fatal("устаревшая проверка", err)
	}
	current, err := store.GetSnapshot(ctx, s.DB, id, 0)
	if err != nil || current.ID != 2 || current.HTML != h || current.MD != m || current.Meta.Title != "Пара" || len(current.Meta.Labels) != 1 {
		t.Fatal(current, err)
	}
	versions, err := store.History(ctx, s.DB, id)
	if err != nil || len(versions) != 2 || versions[0].ID != 2 || versions[1].ID != 1 || versions[1].Meta.Title != "Первая" || versions[1].MD.ID != 0 || versions[1].HTML != h {
		t.Fatal(versions, err)
	}
	var status string
	if err := s.DB.QueryRowContext(ctx, `SELECT status FROM articles WHERE id=?`, id).Scan(&status); err != nil || status != "saved" {
		t.Fatal(status, err)
	}
	t.Run("MalformedDescriptors", func(t *testing.T) {
		var badHTML int64
		if err := s.Writer.QueryRowContext(ctx, `INSERT INTO artifacts(article_id,kind,key,size,sha256,html_origin) VALUES(?,'html','../other.html',1,?,'manual') RETURNING id`, id, h.SHA256).Scan(&badHTML); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Writer.ExecContext(ctx, `INSERT INTO snapshots(id,article_id,html_id,md_id,created_at,job_id,metadata) VALUES
			(3,?,?,?,3,1,'{}'),(4,?,?,?,4,1,'{}'),(5,?,?,?,5,1,'{}'),(6,?,?,?,6,1,'{"Title":42}')`,
			id, h.ID, forged, id, badHTML, m.ID, id, badHTML, forged, id, h.ID, m.ID); err != nil {
			t.Fatal(err)
		}
		card, err := s.Card(ctx, id)
		if err != nil || len(card.History) != 6 || card.Current.ID != 2 || card.Current.HTML != h || card.Current.MD != m {
			t.Fatal("повреждённая история заблокировала карточку", err)
		}
		for _, n := range []int64{5, 6} {
			if _, err := store.GetSnapshot(ctx, s.DB, id, n); !errors.Is(err, store.ErrConflict) {
				t.Fatal("повреждённая версия", n, err)
			}
		}
		if report, err := archive.Verify(ctx, s); err == nil || !strings.Contains(report, "Проблем: 4") {
			t.Fatal(report, err)
		}
		if err := s.DB.QueryRowContext(ctx, `SELECT status FROM articles WHERE id=?`, id).Scan(&status); err != nil || status != "saved" {
			t.Fatal(status, err)
		}
		for _, n := range []int64{3, 4} {
			if _, err := s.Writer.ExecContext(ctx, `UPDATE articles SET current_snapshot_id=?,status='saved' WHERE id=?`, n, id); err != nil {
				t.Fatal(err)
			}
			v, err := store.GetSnapshot(ctx, s.DB, id, 0)
			if err != nil || v.ID != n {
				t.Fatal(n, err)
			}
			good, bad, want := v.HTML, v.MD, "<p>A</p>"
			if n == 4 {
				good, bad, want = v.MD, v.HTML, "# A"
			}
			if data, err := archive.ReadVerified(ctx, dir, good); err != nil || string(data) != want {
				t.Fatal(n, string(data), err)
			}
			if data, err := archive.ReadVerified(ctx, dir, bad); bad.ID == 0 || bad.Key != "" || data != nil || !errors.Is(err, store.ErrInvalid) {
				t.Fatal(n, bad, err)
			}
			if report, err := archive.Verify(ctx, s); err == nil || !strings.Contains(report, "Проблем: 4") {
				t.Fatal(report, err)
			}
			card, err := s.Card(ctx, id)
			if err != nil || card.Status != "check" || card.Current.ID != n || card.Current.HTML != v.HTML || card.Current.MD != v.MD {
				t.Fatal(n, card.Status, err)
			}
		}
	})
}
