package archive

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
	"golang.org/x/sys/unix"
)

type reference struct {
	article source.ArticleID
	kind    string
	id      int64
	detail  string
}

// Collect references in a single SQLite read, releasing the reader before file I/O.
func references(ctx context.Context, s *store.Store) ([]reference, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id,'текущая версия',coalesce(current_snapshot_id,0),status FROM articles
		UNION ALL SELECT v.article_id,'история',v.id,'' FROM snapshots v JOIN articles a ON a.id=v.article_id WHERE v.id IS NOT a.current_snapshot_id
		UNION ALL SELECT DISTINCT article_id,'контрольная точка',html_id,'' FROM jobs WHERE html_id IS NOT NULL
		UNION ALL SELECT i.article_id,'иллюстрация',i.img_id,CASE WHEN h.kind='html' THEN i.mime ELSE '' END
			FROM images i JOIN artifacts h ON h.id=i.html_id AND h.article_id=i.article_id`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var refs []reference
	for rows.Next() {
		var r reference
		if err := rows.Scan(&r.article, &r.kind, &r.id, &r.detail); err != nil {
			return nil, err
		}
		refs = append(refs, r)
	}
	return refs, rows.Err()
}

func checkReference(ctx context.Context, s *store.Store, r reference) error {
	switch r.kind {
	case "текущая версия", "история":
		v, err := store.GetSnapshot(ctx, s.DB, r.article, r.id)
		if err != nil {
			return err
		}
		if r.detail == "html" && v.MD.ID != 0 || r.detail == "saved" && v.MD.ID == 0 || r.detail == "waiting" {
			return store.ErrInvalid
		}
		_, err = ReadVerified(ctx, s.Dir, v.HTML)
		if v.MD.ID != 0 {
			_, mdErr := ReadVerified(ctx, s.Dir, v.MD)
			err = errors.Join(err, mdErr)
		}
		return err
	default:
		a, err := store.ArtifactByID(ctx, s.DB, r.article, r.id)
		if err != nil {
			return err
		}
		if r.kind == "контрольная точка" && a.Kind != "html" || r.kind == "иллюстрация" && a.Kind != "img" {
			return store.ErrInvalid
		}
		data, err := ReadVerified(ctx, s.Dir, a)
		if err == nil && a.Kind == "img" && http.DetectContentType(data) != r.detail {
			return store.ErrInvalid
		}
		return err
	}
}

func Verify(ctx context.Context, s *store.Store) (string, error) {
	var valid bool
	if err := s.DB.QueryRowContext(ctx, `SELECT (SELECT integrity_check FROM pragma_integrity_check)='ok'
		AND NOT EXISTS (SELECT 1 FROM pragma_foreign_key_check)`).Scan(&valid); err != nil {
		return "", err
	}
	if !valid {
		return "", errors.New("нарушена целостность базы данных")
	}
	refs, err := references(ctx, s)
	if err != nil {
		return "", err
	}
	return verifyReferences(ctx, s, refs)
}

// Damaged distinguishes missing or invalid content from an operational I/O failure.
func Damaged(err error) bool {
	return errors.Is(err, store.ErrInvalid) || errors.Is(err, store.ErrConflict) || errors.Is(err, store.ErrNotFound) ||
		errors.Is(err, unix.ENOENT) || errors.Is(err, unix.ELOOP) || errors.Is(err, unix.ENOTDIR)
}

func verifyReferences(ctx context.Context, s *store.Store, refs []reference) (string, error) {
	var report strings.Builder
	counts := make(map[string]int)
	problems := 0
	for i := 0; i < len(refs); i++ {
		r := refs[i]
		if r.kind == "текущая версия" {
			_, _, _, err := s.ArticleTarget(ctx, r.article)
			if err != nil && !errors.Is(err, store.ErrConflict) {
				return report.String(), err
			}
			if err != nil || r.id == 0 && r.detail != "waiting" {
				fmt.Fprintf(&report, "Статья %s: неверные метаданные.\n", r.article)
				problems++
			}
			if r.id == 0 {
				continue
			}
		}
		err := checkReference(ctx, s, r)
		if err != nil && !Damaged(err) {
			return report.String(), err
		}
		if err != nil && r.kind == "текущая версия" && r.detail != "check" {
			markErr := s.MarkCorrupt(ctx, r.article, r.id)
			if errors.Is(markErr, store.ErrConflict) {
				// Publication moved the damaged version into history. Check the replacement too.
				r.kind = "история"
				next := reference{article: r.article, kind: "текущая версия"}
				if err := s.DB.QueryRowContext(ctx, `SELECT current_snapshot_id,status FROM articles WHERE id=?`, r.article).Scan(&next.id, &next.detail); err != nil {
					return report.String(), err
				}
				refs = append(refs, next)
			} else if markErr != nil {
				return report.String(), markErr
			}
		}
		counts[r.kind]++
		if err != nil || r.detail == "check" {
			fmt.Fprintf(&report, "Статья %s: %s №%d требует проверки.\n", r.article, r.kind, r.id)
			problems++
		}
	}
	fmt.Fprintf(&report, "Проверено: %d. История: %d. Контрольные точки: %d. Иллюстрации: %d. Проблем: %d.", counts["текущая версия"], counts["история"], counts["контрольная точка"], counts["иллюстрация"], problems)
	if problems > 0 {
		return report.String(), errors.New("архив требует проверки")
	}
	return report.String(), nil
}
