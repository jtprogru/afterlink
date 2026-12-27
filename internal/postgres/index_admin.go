package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jtprogru/afterlink/internal/logging"
	"github.com/jtprogru/afterlink/internal/store"
)

const currentMarkdown = ` FROM public.articles a
	JOIN public.checked_snapshots s ON s.id=a.current_snapshot_id AND s.article_id=a.id AND s.md_id IS NOT NULL `

// Повреждённая привязка Markdown — пропуск, а не отсутствие документа.
const indexCoverage = currentMarkdown + ` LEFT JOIN public.artifacts m ON m.id=s.verified_md_id ` + bulkIndex

type indexCounts struct {
	markdown, indexed, parts        int64
	pending, retry, leased, delayed int64
}

func (l *Library) indexCounts(ctx context.Context) (indexCounts, error) {
	var c indexCounts
	if err := l.checkBinding(ctx); err != nil {
		return c, err
	}
	err := l.conn.QueryRow(ctx, `WITH docs AS (
		SELECT idx.article_id,idx.part_count`+indexCoverage+`),
		events AS (SELECT attempts,coalesce(lease_until>coalesce($1::timestamptz,statement_timestamp()),false) AS leased,
			next_at>coalesce($1,statement_timestamp()) AS delayed FROM public.outbox WHERE delivered_at IS NULL)
		SELECT (SELECT count(*) FROM docs), (SELECT count(article_id) FROM docs),
			(SELECT coalesce(sum(part_count),0) FROM docs),
			count(*), count(*) FILTER (WHERE attempts>0 AND NOT leased),
			count(*) FILTER (WHERE leased), count(*) FILTER (WHERE delayed AND NOT leased)
		FROM events`, l.outboxNow).Scan(&c.markdown, &c.indexed, &c.parts, &c.pending, &c.retry, &c.leased, &c.delayed)
	return c, err
}

// IndexStatus сверяет редакции и отпечатки в БД, не читая сами Markdown.
func (l *Library) IndexStatus(ctx context.Context) (string, error) {
	c, err := l.indexCounts(ctx)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("markdown=%d indexed=%d lag=%d parts=%d outbox_pending=%d outbox_retry=%d outbox_leased=%d outbox_delayed=%d",
		c.markdown, c.indexed, c.markdown-c.indexed, c.parts, c.pending, c.retry, c.leased, c.delayed), nil
}

func (l *Library) indexDocuments(ctx context.Context, filter string) ([]indexEvent, error) {
	rows, err := l.conn.Query(ctx, `SELECT a.id,a.revision`+currentMarkdown+filter+` ORDER BY a.seq`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (indexEvent, error) {
		var e indexEvent
		err := row.Scan(&e.article, &e.revision)
		return e, err
	})
}

// RebuildIndex возвращает число документов переключённого поколения, не событий.
func (l *Library) RebuildIndex(ctx context.Context) (n int, err error) {
	start := time.Now()
	log := logging.From(ctx).With("component", "indexer", "event", "index.rebuild")
	defer func() {
		result := log.With("indexed", n, "duration_ms", time.Since(start).Milliseconds())
		if err != nil {
			result.Error("Ошибка пересборки индекса", "stage", "rebuild", "reason", indexReason(err))
			return
		}
		result.Info("Индекс пересобран")
	}()
	if err := l.checkBinding(ctx); err != nil {
		return 0, err
	}
	// Таблицы живут только в этой сессии, в том числе при обрыве процесса.
	if _, err := l.conn.Exec(ctx, `CREATE TEMP TABLE rebuild_documents (LIKE public.search_documents, PRIMARY KEY(article_id));
		CREATE TEMP TABLE rebuild_parts (LIKE public.search_parts, PRIMARY KEY(article_id,block_no,part_no))`); err != nil {
		return 0, err
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_, dropErr := l.conn.Exec(cleanup, `DROP TABLE pg_temp.rebuild_parts,pg_temp.rebuild_documents`)
		err = errors.Join(err, dropErr)
	}()
	// Во втором срезе нужны только поступившие и изменившиеся статьи.
	for range 2 {
		docs, err := l.indexDocuments(ctx, `WHERE NOT EXISTS (SELECT FROM pg_temp.rebuild_documents d
			WHERE d.article_id=a.id AND d.revision=a.revision AND d.snapshot_id=s.id)`)
		if err != nil {
			return 0, err
		}
		for _, e := range docs {
			d, err := l.project(ctx, e)
			if ctx.Err() != nil {
				return 0, ctx.Err()
			}
			if err != nil {
				return 0, err
			}
			if err := pgx.BeginFunc(ctx, l.conn, func(tx pgx.Tx) error {
				return d.save(ctx, tx, "pg_temp.rebuild_")
			}); err != nil {
				return 0, err
			}
			log.Debug("Проекция подготовлена для пересборки", "snapshot_id", d.SnapshotID)
		}
	}
	err = l.write(ctx, func(tx pgx.Tx) error {
		// Ни аренда, ни отсрочка не снимаются пересборкой. Все изменения видны только после COMMIT.
		_, err := tx.Exec(ctx, `UPDATE public.outbox o SET delivered_at=coalesce($1::timestamptz,statement_timestamp()),token=NULL,lease_until=NULL
			FROM pg_temp.rebuild_documents d WHERE o.delivered_at IS NULL AND o.article_id=d.article_id AND o.revision<=d.revision
			AND o.next_at<=coalesce($1,statement_timestamp()) AND (o.lease_until IS NULL OR o.lease_until<=coalesce($1,statement_timestamp()))`, l.outboxNow)
		if err != nil {
			return err
		}
		var pending bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM public.outbox WHERE delivered_at IS NULL)`).Scan(&pending); err != nil {
			return err
		}
		if pending {
			return store.ErrConflict
		}
		// DELETE, не TRUNCATE: старые снимки MVCC должны продолжать видеть обе таблицы.
		if _, err := tx.Exec(ctx, `DELETE FROM public.search_parts; DELETE FROM public.search_documents;
			INSERT INTO public.search_documents SELECT * FROM pg_temp.rebuild_documents;
			INSERT INTO public.search_parts SELECT * FROM pg_temp.rebuild_parts`); err != nil {
			return err
		}
		var complete bool
		if err := tx.QueryRow(ctx, `SELECT count(*),count(*)=count(idx.article_id)
			AND count(*)=(SELECT count(*) FROM public.search_documents)`+indexCoverage).Scan(&n, &complete); err != nil {
			return err
		}
		if !complete {
			return store.ErrConflict
		}
		_, err = tx.Exec(ctx, `UPDATE public.library_meta SET search_generation=search_generation+1 WHERE singleton`)
		return err
	})
	if err != nil {
		return 0, err
	}
	return n, nil
}
