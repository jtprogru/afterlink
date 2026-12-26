package postgres

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jtprogru/afterlink/internal/archive"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

type objectDeleter interface {
	archive.BlobReader
	List(context.Context, func(string, int64) error) error
	DeleteArticleObject(context.Context, source.ArticleID, string) error
}

func (l *Library) DeletionEnabled() bool {
	return l.deletion && l.deleter != nil
}

// Сам дамп не даёт разрешения на удаление в восстановленном бакете.
func (l *Library) EnableDeletion(ctx context.Context, client objectDeleter) error {
	if !l.deletion || client == nil {
		return store.ErrConflict
	}
	if err := l.checkObjectMarker(ctx, client); err != nil {
		return err
	}
	l.deleter = client
	return l.ResumeDeletion(ctx)
}

// Включаем и потерянные ответы PUT: у них есть резерв, но может не быть артефакта.
const articleObjects = `SELECT article_id,object_key FROM public.artifacts
 UNION ALL SELECT article_id,html_key FROM public.jobs WHERE html_key IS NOT NULL
 UNION ALL SELECT article_id,md_key FROM public.jobs WHERE md_key IS NOT NULL
 UNION ALL SELECT article_id,object_key FROM public.images`

// Старый владелец мог остановиться между резервированием и PUT. Сеансовая
// блокировка не держит SQL-транзакцию при записи объекта.
func (l *Library) putReserved(ctx context.Context, a store.Artifact, data []byte) (err error) {
	if _, err = l.conn.Exec(ctx, `SELECT pg_advisory_lock_shared(hashtextextended($1,1))`, a.ArticleID); err != nil {
		return err
	}
	defer func() {
		release, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_, e := l.conn.Exec(release, `SELECT pg_advisory_unlock_shared(hashtextextended($1,1))`, a.ArticleID)
		err = errors.Join(err, e)
	}()
	var reserved bool
	if err = l.conn.QueryRow(ctx, `SELECT EXISTS(SELECT FROM (`+articleObjects+`) r WHERE article_id=$1 AND object_key=$2)`, a.ArticleID, a.Key).Scan(&reserved); err != nil {
		return err
	}
	if !reserved {
		return store.ErrLease
	}
	return putVerified(ctx, l.objects, a, data)
}

func (l *Library) DeleteArticle(ctx context.Context, id source.ArticleID, seq, expected, lastJob int64) error {
	if _, err := source.ParseArticleID(string(id)); err != nil || !l.DeletionEnabled() || seq < 1 || expected < 0 || lastJob < 0 {
		return store.ErrInvalid
	}
	if err := l.checkObjectMarker(ctx, l.deleter); err != nil {
		return err
	}
	err := l.write(ctx, func(tx pgx.Tx) error {
		var ok bool
		err := tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock(hashtextextended($1,1)) AND EXISTS (
			SELECT FROM public.articles WHERE id=$1 AND seq=$2 AND coalesce(current_snapshot_id,0)=$3
			AND coalesce((SELECT max(job_no) FROM public.jobs WHERE article_id=$1 AND NOT superseded),0)=$4
			AND NOT EXISTS(SELECT FROM public.jobs WHERE article_id=$1 AND finished_at IS NULL)
			AND NOT EXISTS(SELECT FROM public.outbox WHERE article_id=$1 AND lease_until>clock_timestamp()))`, id, seq, expected, lastJob).Scan(&ok)
		if err != nil {
			return err
		}
		if !ok {
			return store.ErrConflict
		}
		if _, _, err := articleTarget(ctx, tx, id); err != nil {
			return err
		}
		if err := checkDiscoveryOwner(ctx, tx, id); err != nil {
			return err
		}
		var keys []string
		err = tx.QueryRow(ctx, `WITH refs AS (`+articleObjects+`), owned AS (SELECT DISTINCT object_key FROM refs WHERE article_id=$1)
		 SELECT ARRAY(SELECT object_key FROM owned ORDER BY object_key),
		 NOT EXISTS (SELECT FROM refs JOIN owned USING(object_key) WHERE article_id<>$1)`, id).Scan(&keys, &ok)
		if err != nil {
			return err
		}
		if !ok {
			return store.ErrConflict
		}
		for _, key := range keys {
			if _, err := store.ParseArtifactKey(id, key); err != nil {
				return store.ErrConflict
			}
		}
		if _, err = tx.Exec(ctx, `INSERT INTO public.article_cleanup(seq,article_id,object_keys) VALUES($1,$2,$3)`, seq, id, keys); err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `SET CONSTRAINTS ALL DEFERRED`); err != nil {
			return err
		}
		for _, sql := range []string{
			`DELETE FROM public.discovery_origins WHERE discovery_id IN (SELECT discovery_id FROM public.discoveries WHERE article_id=$1)`,
			`DELETE FROM public.discoveries WHERE article_id=$1`,
			`DELETE FROM public.search_documents WHERE article_id=$1`,
			`DELETE FROM public.outbox WHERE article_id=$1`,
			`DELETE FROM public.metadata_overrides WHERE article_id=$1`,
			`DELETE FROM public.images WHERE article_id=$1`,
			`UPDATE public.articles SET current_snapshot_id=NULL WHERE id=$1`,
			`DELETE FROM public.snapshots WHERE article_id=$1`,
			`DELETE FROM public.artifacts WHERE article_id=$1`,
			`DELETE FROM public.jobs WHERE article_id=$1`,
			`DELETE FROM public.articles WHERE id=$1`,
		} {
			if _, err = tx.Exec(ctx, sql, id); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	return l.cleanupArticle(ctx, seq)
}

func checkDiscoveryOwner(ctx context.Context, tx pgx.Tx, id source.ArticleID) error {
	var identity, raw string
	err := tx.QueryRow(ctx, `SELECT identity,url FROM public.discoveries WHERE article_id=$1`, id).Scan(&identity, &raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	a, err := source.Resolve(raw)
	if err != nil || a.ArticleID() != id || store.ArticleIdentity(a) != identity {
		return store.ErrConflict
	}
	return nil
}

// Повторяем только зафиксированные удаления, никогда не удаляем по префиксу.
func (l *Library) ResumeDeletion(ctx context.Context) error {
	if !l.deletion {
		return nil
	}
	if err := l.checkBinding(ctx); err != nil {
		return err
	}
	rows, err := l.conn.Query(ctx, `SELECT seq FROM public.article_cleanup WHERE article_id IS NOT NULL ORDER BY seq`)
	if err != nil {
		return err
	}
	seqs, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return err
	}
	for _, seq := range seqs {
		if err = l.cleanupArticle(ctx, seq); err != nil {
			return err
		}
	}
	return l.cleanupLateUploads(ctx)
}

// Даже подтверждённый ключ мог быть записан повтором, пока первый PUT ещё в пути.
// Сначала полностью читаем список бакета, удаляем только совпавшие с журналом ключи.
func (l *Library) cleanupLateUploads(ctx context.Context) error {
	rows, err := l.conn.Query(ctx, `SELECT unnest(removed_hashes) FROM public.article_cleanup`)
	if err != nil {
		return err
	}
	removed := make(map[string]bool)
	var digest string
	if _, err = pgx.ForEachRow(rows, []any{&digest}, func() error { removed[digest] = true; return nil }); err != nil || len(removed) == 0 {
		return err
	}
	if !l.DeletionEnabled() {
		return store.ErrCleanupPending
	}
	var late []string
	if err = l.deleter.List(ctx, func(key string, _ int64) error {
		if removed[fmt.Sprintf("%x", sha256.Sum256([]byte(key)))] {
			late = append(late, key)
		}
		return nil
	}); err != nil {
		return store.ErrCleanupPending
	}
	for _, key := range late {
		owner, _, _ := strings.Cut(strings.TrimPrefix(key, "objects/"), "/")
		var live bool
		err = l.conn.QueryRow(ctx, `SELECT EXISTS(SELECT FROM (`+articleObjects+`) r WHERE object_key=$1)`, key).Scan(&live)
		if err != nil || live || l.removeObject(ctx, source.ArticleID(owner), key) != nil {
			return store.ErrCleanupPending
		}
	}
	return nil
}

func (l *Library) removeObject(ctx context.Context, id source.ArticleID, key string) error {
	if l.checkBinding(ctx) != nil || l.checkObjectMarker(ctx, l.deleter) != nil || l.deleter.DeleteArticleObject(ctx, id, key) != nil {
		return store.ErrCleanupPending
	}
	return nil
}

func (l *Library) cleanupArticle(ctx context.Context, seq int64) error {
	var id source.ArticleID
	var keys []string
	var safe bool
	err := l.conn.QueryRow(ctx, `SELECT article_id,object_keys,
		NOT EXISTS(SELECT FROM public.articles WHERE id=c.article_id)
		AND NOT EXISTS(SELECT FROM (`+articleObjects+`) r WHERE object_key=ANY(c.object_keys))
		FROM public.article_cleanup c WHERE seq=$1 AND article_id IS NOT NULL`, seq).Scan(&id, &keys, &safe)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil || !safe || !l.DeletionEnabled() {
		return store.ErrCleanupPending
	}
	for _, key := range keys {
		if _, err := store.ParseArtifactKey(id, key); err != nil {
			return store.ErrCleanupPending
		}
	}
	for _, key := range keys {
		if err := l.removeObject(ctx, id, key); err != nil {
			return err
		}
	}
	err = l.write(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE public.article_cleanup SET article_id=NULL,object_keys='{}',
			removed_hashes=ARRAY(SELECT encode(sha256(convert_to(k,'UTF8')),'hex') FROM unnest(object_keys) k)
			WHERE seq=$1 AND article_id=$2`, seq, id); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `DELETE FROM public.article_cleanup WHERE article_id IS NULL AND cardinality(removed_hashes)=0 AND seq<(SELECT max(seq) FROM public.article_cleanup)`)
		return err
	})
	if err != nil {
		return store.ErrCleanupPending
	}
	return nil
}
