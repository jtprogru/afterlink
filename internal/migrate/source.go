package migrate

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/jtprogru/afterlink/internal/archive"
	"github.com/jtprogru/afterlink/internal/store"
)

type Summary struct {
	Articles, Snapshots, Objects, Bytes int64
}

// CheckSource проверяет остановленную копию. Менять каталог во время проверки нельзя.
func CheckSource(ctx context.Context, dir string) (Summary, error) {
	return checkSource(ctx, dir, nil, nil)
}

func checkSource(ctx context.Context, dir string, object func(store.Artifact, []byte) error, inspect func(*store.Store) error) (result Summary, err error) {
	if err := ctx.Err(); err != nil {
		return Summary{}, err
	}
	if _, err := os.Lstat(filepath.Join(dir, "afterlink.sqlite3-journal")); !errors.Is(err, os.ErrNotExist) {
		return Summary{}, errors.New("не подтверждено отсутствие журнала SQLite")
	}
	s, err := store.Open(ctx, dir, true)
	if err != nil {
		return Summary{}, errors.New("не удалось открыть или проверить исходную библиотеку")
	}
	defer func() {
		if closeErr := s.Close(); err == nil && closeErr != nil {
			result, err = Summary{}, errors.New("не удалось закрыть исходную библиотеку")
		}
		if ctx.Err() != nil {
			result, err = Summary{}, ctx.Err()
		}
	}()

	// Экспорт сверяет ID и каноническую пару с сохранённым URL каждой статьи.
	n, err := s.ExportArticles(ctx, io.Discard)
	if err != nil {
		return Summary{}, errors.New("не удалось проверить идентификаторы статей")
	}
	result.Articles = int64(n)
	if err := s.DB.QueryRowContext(ctx, `SELECT count(*) FROM snapshots`).Scan(&result.Snapshots); err != nil {
		return Summary{}, errors.New("не удалось подсчитать снимки")
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT id,article_id,kind,key,size,sha256,coalesce(html_origin,'') FROM artifacts ORDER BY id`)
	if err != nil {
		return Summary{}, errors.New("не удалось открыть список объектов")
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var a store.Artifact
		if err := rows.Scan(&a.ID, &a.ArticleID, &a.Kind, &a.Key, &a.Size, &a.SHA256, &a.HTMLOrigin); err != nil {
			return Summary{}, errors.New("не удалось прочитать описание объекта")
		}
		data, err := archive.ReadVerified(ctx, s.Dir, a)
		if err != nil || object != nil && object(a, data) != nil {
			return Summary{}, fmt.Errorf("не удалось проверить объект №%d", a.ID)
		}
		result.Objects++
		result.Bytes += a.Size
	}
	if rows.Err() != nil {
		return Summary{}, errors.New("не удалось прочитать список объектов")
	}
	if inspect != nil {
		if err := inspect(s); err != nil {
			return Summary{}, err
		}
	}
	return result, nil
}
