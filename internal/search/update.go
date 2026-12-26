package search

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
	"golang.org/x/sys/unix"
)

type Report struct {
	Total, WithoutMD, Unreadable, Extraction, Changed      int
	Added, Replaced, Unchanged, Removed, Verified, Undated int
}

func (p Report) Represented() int { return p.Added + p.Replaced + p.Unchanged }

func (p Report) partial() bool { return p.Unreadable+p.Extraction+p.Changed > 0 }

func (p Report) String() string {
	return fmt.Sprintf("Всего: %d; без Markdown: %d; ошибки чтения: %d; ошибки извлечения: %d; изменилось: %d; "+
		"представлено: %d (добавлено: %d, заменено: %d, без изменений: %d); выбыло: %d; "+
		"байты проверены: %d; дата неизвестна: %d из %d",
		p.Total, p.WithoutMD, p.Unreadable, p.Extraction, p.Changed,
		p.Represented(), p.Added, p.Replaced, p.Unchanged, p.Removed, p.Verified, p.Undated, p.Represented())
}

const fields = `d.seq,d.article_id,d.snapshot_id,d.md_id,d.md_key,d.size,d.sha256,d.title,d.author,d.site,d.url,d.published_at`

func scanDocument(row *sql.Rows) (store.SearchDocument, error) {
	var d store.SearchDocument
	err := row.Scan(&d.Seq, &d.ID, &d.SnapshotID, &d.MD.ID, &d.MD.Key, &d.MD.Size, &d.MD.SHA256, &d.Title, &d.Author, &d.Site, &d.URL, &d.PublishedAt)
	d.MD.Kind = "md"
	d.MD.ArticleID = d.ID
	return d, err
}

func indexed(ctx context.Context, q store.Queryer, ids []source.ArticleID) (map[source.ArticleID]store.SearchDocument, error) {
	query := `SELECT ` + fields + ` FROM documents d`
	var args []any
	if ids != nil {
		query += ` WHERE d.article_id=?`
		args = append(args, ids[0])
	}
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	all := make(map[source.ArticleID]store.SearchDocument)
	for rows.Next() {
		d, err := scanDocument(rows)
		if err != nil {
			return nil, err
		}
		all[d.ID] = d
	}
	return all, rows.Err()
}

func remove(ctx context.Context, tx *sql.Tx, d store.SearchDocument) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM documents_fts WHERE rowid=?`, d.Seq); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM blocks WHERE article_id=?`, d.ID); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM documents WHERE article_id=?`, d.ID)
	return err
}

func replace(ctx context.Context, db *sql.DB, old, d store.SearchDocument, md string, blocks []block) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if blocks == nil {
		if _, err = tx.ExecContext(ctx, `UPDATE documents SET title=?,author=?,published_at=? WHERE article_id=?`, d.Title, d.Author, d.PublishedAt, d.ID); err != nil {
			return err
		}
		if old.Title != d.Title {
			if _, err = tx.ExecContext(ctx, `UPDATE documents_fts SET title=? WHERE rowid=?`, d.Title, d.Seq); err != nil {
				return err
			}
		}
	} else {
		if old.ID != "" {
			if err = remove(ctx, tx, old); err != nil {
				return err
			}
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO documents VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`, d.Seq, d.ID, d.SnapshotID, d.MD.ID, d.MD.Key, d.MD.Size, d.MD.SHA256, d.Title, d.Author, d.Site, d.URL, d.PublishedAt, utf8.RuneCountInString(md)); err != nil {
			return err
		}
		var headings, body strings.Builder
		stmt, err := tx.PrepareContext(ctx, `INSERT INTO blocks VALUES(?,?,?,?,?,?)`)
		if err != nil {
			return err
		}
		for i, b := range blocks {
			if _, err = stmt.ExecContext(ctx, d.ID, i+1, b.kind, b.section, b.start, b.end); err != nil {
				return err
			}
			dst := &body
			if b.kind == "heading" {
				dst = &headings
			}
			dst.WriteString(b.text)
			dst.WriteByte('\n')
		}
		if err = stmt.Close(); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO documents_fts(rowid,title,headings,body) VALUES(?,?,?,?)`, d.Seq, d.Title, headings.String(), body.String()); err != nil {
			return err
		}
	}
	if _, err = tx.ExecContext(ctx, `UPDATE index_meta SET generation=?`, rand.Text()); err != nil {
		return err
	}
	return tx.Commit()
}

func reconcile(ctx context.Context, s *store.Store, db *sql.DB, ids []source.ArticleID) (Report, error) {
	var p Report
	current, err := store.SearchRecords(ctx, s.DB, ids, 0)
	if err != nil {
		return p, err
	}
	previous, err := indexed(ctx, db, ids)
	if err != nil {
		return p, err
	}
	p.Total = len(current)
	for id, row := range current {
		if err = ctx.Err(); err != nil {
			return p, err
		}
		d := row.SearchDocument
		if d.MD.ID == 0 {
			p.WithoutMD++
			continue
		}
		old := previous[id]
		delete(previous, id)
		md, err := markdown(ctx, s, d)
		if err != nil {
			p.Unreadable++
			continue
		}
		p.Verified++
		var blocks []block
		if old.SnapshotID != d.SnapshotID || old.MD != d.MD || old.Seq != d.Seq || old.URL != d.URL || old.Site != d.Site {
			blocks, err = extract(ctx, md)
			if err != nil {
				p.Extraction++
				continue
			}
		}
		now, err := store.SearchRecords(ctx, s.DB, []source.ArticleID{id}, 0)
		if err != nil {
			return p, err
		}
		if now[id].SearchDocument != d {
			p.Changed++
			continue
		}
		if d.PublishedAt == "" {
			p.Undated++
		}
		if d == old {
			p.Unchanged++
			continue
		}
		if err = replace(ctx, db, old, d, md, blocks); err != nil {
			return p, err
		}
		if old.ID == "" {
			p.Added++
		} else {
			p.Replaced++
		}
	}
	if err = ctx.Err(); err != nil || ids != nil {
		return p, err
	}
	// Only a completed full catalog scan may retire missing documents.
	if len(previous) > 0 {
		now, err := store.SearchRecords(ctx, s.DB, nil, 0)
		if err != nil {
			return p, err
		}
		for id := range previous {
			if now[id].MD.ID != 0 {
				delete(previous, id)
			}
		}
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return p, err
	}
	defer func() { _ = tx.Rollback() }()
	for _, d := range previous {
		if err = remove(ctx, tx, d); err != nil {
			return p, err
		}
		p.Removed++
	}
	data, err := json.Marshal(p)
	if err != nil {
		return p, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE index_meta SET completed=?,report=?,generation=CASE WHEN ? THEN ? ELSE generation END`, time.Now().UnixMilli(), string(data), p.Removed > 0, rand.Text()); err != nil {
		return p, err
	}
	return p, tx.Commit()
}

func update(ctx context.Context, s *store.Store, ids []source.ArticleID) (p Report, err error) {
	binding, err := s.SearchBinding()
	if err != nil {
		return p, ErrUnavailable
	}
	if err = existing(s.Dir); err != nil {
		return p, err
	}
	w, err := lock(ctx, filepath.Join(s.Dir, writerName), false, unix.LOCK_EX|unix.LOCK_NB)
	if err != nil {
		return p, err
	}
	defer func() { err = errors.Join(err, w.Close()) }()
	g, err := lock(ctx, filepath.Join(s.Dir, generationName), false, unix.LOCK_SH|unix.LOCK_NB)
	if err != nil {
		return p, err
	}
	defer func() { err = errors.Join(err, g.Close()) }()
	path := filepath.Join(s.Dir, indexName)
	if err = inspect(ctx, path, binding, nil); err != nil {
		return p, err
	}
	release, err := acquire(path)
	if err != nil {
		return p, err
	}
	defer release()
	db, err := connect(path, "rw")
	if err != nil {
		return p, err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	if err = validate(ctx, db, binding); err != nil {
		return p, err
	}
	return reconcile(ctx, s, db, ids)
}

func Update(ctx context.Context, s *store.Store) (string, error) { return outcome(update(ctx, s, nil)) }

// Notify is best effort after publication; it neither enables search nor advances the full scan time.
func Notify(ctx context.Context, s *store.Store, id source.ArticleID) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	p, err := update(ctx, s, []source.ArticleID{id})
	if errors.Is(err, ErrMissing) {
		return nil
	}
	if err != nil {
		return safeError(err)
	}
	if p.partial() {
		return ErrPartial
	}
	return nil
}

type Coverage struct {
	Report
	Completed  int64
	Documents  int
	Generation string
}

func coverage(ctx context.Context, q store.Queryer) (Coverage, error) {
	var c Coverage
	var data string
	err := q.QueryRowContext(ctx, `SELECT completed,report,generation,(SELECT count(*) FROM documents) FROM index_meta`).Scan(&c.Completed, &data, &c.Generation, &c.Documents)
	if err == nil && json.Unmarshal([]byte(data), &c.Report) != nil {
		return c, ErrDamaged
	}
	return c, err
}

// CheckCatalog проверяет текущие документы FTS5, а не отчёт последнего полного прохода.
func CheckCatalog(ctx context.Context, s *store.Store) error {
	return readIndex(ctx, s, func(tx *sql.Tx) error {
		docs, err := indexed(ctx, tx, nil)
		if err != nil {
			return err
		}
		lag, err := catalogLag(ctx, s, docs)
		if err == nil && lag != 0 {
			return ErrPartial
		}
		return err
	})
}

func catalogLag(ctx context.Context, s *store.Store, docs map[source.ArticleID]store.SearchDocument) (int, error) {
	current, err := store.SearchRecords(ctx, s.DB, nil, 0)
	if err != nil {
		return 0, err
	}
	lag := 0
	for id, r := range current {
		if r.MD.ID != 0 {
			if docs[id] != r.SearchDocument {
				lag++
			}
			delete(docs, id)
		}
	}
	return lag + len(docs), nil
}

func Status(ctx context.Context, s *store.Store) (string, error) {
	if _, err := reference(); err != nil {
		return "FTS5 недоступен", ErrUnavailable
	}
	var c Coverage
	var docs map[source.ArticleID]store.SearchDocument
	var size int64
	err := readIndex(ctx, s, func(tx *sql.Tx) error {
		st, err := private(filepath.Join(s.Dir, indexName))
		if err != nil {
			return err
		}
		size = st.Size
		c, err = coverage(ctx, tx)
		if err != nil {
			return err
		}
		docs, err = indexed(ctx, tx, nil)
		return err
	})
	if err != nil {
		err = safeError(err)
		return fmt.Sprintf("FTS5 доступен; %v. Для сборки — afterlink search rebuild.", err), err
	}
	lag, err := catalogLag(ctx, s, docs)
	if err != nil {
		return "Не удалось сверить каталог", safeError(err)
	}
	state := "готов"
	w, err := lock(ctx, filepath.Join(s.Dir, writerName), false, unix.LOCK_SH|unix.LOCK_NB)
	if err == nil {
		err = safeError(w.Close())
	}
	if err != nil {
		state = err.Error()
	} else if c.partial() {
		state = "неполное покрытие"
		err = ErrPartial
	}
	return fmt.Sprintf("FTS5 доступен; индекс: %s; документов: %d; размер: %d байт; расхождений с каталогом: %d. Последний полный проход %s. %s", state, c.Documents, size, lag, time.UnixMilli(c.Completed).UTC().Format(time.RFC3339), c.String()), err
}
