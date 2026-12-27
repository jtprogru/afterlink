package postgres

import (
	"cmp"
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jtprogru/afterlink/internal/feeds"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

// Read the bucket outside SQL. Under READ COMMITTED, only statements after the
// lock see additions committed while we waited; never combine them in a CTE.
func (l *Library) write(ctx context.Context, fn func(pgx.Tx) error) error {
	return l.writeWithLockTimeout(ctx, 0, fn)
}

func (l *Library) writeWithLockTimeout(ctx context.Context, timeout time.Duration, fn func(pgx.Tx) error) error {
	wait := ctx
	if timeout > 0 {
		var cancel context.CancelFunc
		wait, cancel = context.WithTimeout(ctx, 2*timeout)
		defer cancel()
	}
	if err := l.checkMarker(wait); err != nil {
		return err
	}
	return pgx.BeginTxFunc(ctx, l.conn, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		if timeout > 0 {
			// Пусть ожидание первым прервёт PostgreSQL: отмена pgx закрывает выделенное соединение.
			deadline, _ := wait.Deadline()
			ms := min(timeout, time.Until(deadline)/2).Milliseconds()
			if ms < 1 {
				return context.DeadlineExceeded
			}
			if _, err := tx.Exec(wait, `SELECT set_config('lock_timeout',$1,true)`, strconv.FormatInt(ms, 10)); err != nil {
				return err
			}
		}
		var valid, writable bool
		err := tx.QueryRow(wait, `SELECT instance_id=$1 AND schema_version=$2,pg_try_advisory_xact_lock_shared(`+backupLock+`)
			FROM public.library_meta WHERE singleton FOR UPDATE`, l.id, SchemaVersion).Scan(&valid, &writable)
		if err != nil {
			var pgErr *pgconn.PgError
			if timeout > 0 && errors.As(err, &pgErr) && pgErr.Code == "55P03" {
				return context.DeadlineExceeded
			}
			return cmp.Or(wait.Err(), ErrDatabase)
		}
		if !valid {
			return ErrBinding
		}
		if !writable {
			return store.ErrConflict
		}
		return fn(tx)
	})
}

// Даже после удаления последней ссылки не переиспользуем уже выданный seq.
func (l *Library) boundarySQL() string {
	if l.deletion {
		return `greatest(coalesce(max(seq),0),(SELECT max(seq) FROM public.article_cleanup))`
	}
	return `coalesce(max(seq),0)`
}

// Boundary returns the committed article cursor, ordered with whole batches.
func (l *Library) Boundary(ctx context.Context) (int64, error) {
	var n int64
	err := l.write(ctx, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT `+l.boundarySQL()+` FROM public.articles`).Scan(&n)
	})
	return n, err
}

// AddArticles records manual additions in input order without queueing work.
func (l *Library) AddArticles(ctx context.Context, addresses []source.Address, now int64) ([]store.ArticleAddition, error) {
	aliases := make(legacyAliases)
	for _, a := range addresses {
		if resolved, err := source.Resolve(a.URL); err != nil || resolved != a {
			return nil, store.ErrInvalid
		}
		aliases.add(a, a.URL)
	}
	out := make([]store.ArticleAddition, len(addresses))
	err := l.write(ctx, func(tx pgx.Tx) error {
		if err := aliases.adopt(ctx, tx); err != nil {
			return err
		}
		for i, a := range addresses {
			added, err := l.addArticle(ctx, tx, a, "manual", source.Metadata{}, now)
			if err != nil {
				return err
			}
			out[i] = added
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// Both delivery and admission must validate the pair as well as the derived ID.
func existingArticle(ctx context.Context, tx pgx.Tx, a source.Address) (bool, error) {
	id := a.ArticleID()
	var found source.ArticleID
	var existing source.Address
	err := tx.QueryRow(ctx, `SELECT id,adapter,external_key,url FROM public.articles WHERE id=$1 OR (adapter=$2 AND external_key=$3)`, id, a.Adapter, a.ExternalKey).Scan(&found, &existing.Adapter, &existing.ExternalKey, &existing.URL)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if resolved, err := source.Resolve(existing.URL); err != nil || resolved != existing || found != id || !a.SameArticle(existing) {
		return false, store.ErrConflict
	}
	return true, nil
}

// The caller holds the library lock and has resolved the address without a GET.
func (l *Library) addArticle(ctx context.Context, tx pgx.Tx, a source.Address, origin string, meta source.Metadata, now int64) (store.ArticleAddition, error) {
	exists, err := existingArticle(ctx, tx, a)
	if err != nil {
		return store.ArticleAddition{}, err
	}
	id := a.ArticleID()
	if !exists {
		if l.deletion {
			var pending bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM public.article_cleanup WHERE article_id=$1)`, id).Scan(&pending); err != nil {
				return store.ArticleAddition{}, err
			}
			if pending {
				return store.ArticleAddition{}, store.ErrConflict
			}
		}
		if meta.PublishedAt != "" {
			if _, err := time.Parse(time.RFC3339, meta.PublishedAt); err != nil {
				return store.ArticleAddition{}, store.ErrInvalid
			}
		}
		_, err = tx.Exec(ctx, `INSERT INTO public.articles(id,adapter,external_key,url,seq,origin,initial_metadata,created_at)
			SELECT $1,$2,$3,$4,`+l.boundarySQL()+`+1,$5,$6,$7 FROM public.articles`, id, a.Adapter, a.ExternalKey, a.URL, origin, meta, time.UnixMilli(now))
		if err != nil {
			return store.ArticleAddition{}, err
		}
	}
	discovery, linked, err := existingDiscovery(ctx, tx, store.ArticleIdentity(a), a, &id)
	if err != nil {
		return store.ArticleAddition{}, err
	}
	if discovery != 0 && !linked {
		if _, err := tx.Exec(ctx, `UPDATE public.discoveries SET article_id=$1 WHERE discovery_id=$2`, id, discovery); err != nil {
			return store.ArticleAddition{}, err
		}
	}
	return store.ArticleAddition{ID: id, Inserted: !exists}, nil
}

// При двух строках сначала проверяем занятую связь: чужой article_id нельзя перепривязать.
func existingDiscovery(ctx context.Context, tx pgx.Tx, identity string, a source.Address, article *source.ArticleID) (int64, bool, error) {
	var id int64
	var key, raw string
	var linked *source.ArticleID
	err := tx.QueryRow(ctx, `SELECT discovery_id,identity,url,article_id FROM public.discoveries
		WHERE identity_digest=$1 OR article_id=$2 ORDER BY article_id NULLS LAST LIMIT 1`, feeds.Digest(identity), article).Scan(&id, &key, &raw, &linked)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	if key != identity || linked != nil && (article == nil || *linked != *article) {
		return 0, false, store.ErrConflict
	}
	if a.IsGeneric() && raw != a.URL {
		return 0, false, store.ErrConflict
	}
	if a.Adapter != "" && raw != a.URL {
		addr, err := source.Resolve(raw)
		if err != nil || store.ArticleIdentity(addr) != identity {
			return 0, false, store.ErrConflict
		}
	}
	return id, linked != nil, nil
}
