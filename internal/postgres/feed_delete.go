package postgres

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jtprogru/afterlink/internal/store"
)

func (l *Library) FeedDeletionEnabled(ctx context.Context) bool {
	return l.readSnapshot(ctx, func(tx pgx.Tx) error {
		_, err := feedDeletionMode(ctx, tx)
		return err
	}) == nil
}

// Session может пережить установку расширения. Сначала фиксируем определение
// таблицы до конца транзакции, затем проверяем сам столбец и штатный CHECK.
func feedDeletionMode(ctx context.Context, tx pgx.Tx) (bool, error) {
	if _, err := tx.Exec(ctx, `LOCK TABLE public.discoveries IN ACCESS SHARE MODE`); err != nil {
		return false, err
	}
	var writable, column, checked bool
	err := tx.QueryRow(ctx, `SELECT ready AND NOT pg_is_in_recovery() AND current_setting('default_transaction_read_only')='off'
		AND has_table_privilege('public.library_meta','UPDATE')
		AND has_column_privilege('public.discoveries','origin_removed','UPDATE')
		AND has_table_privilege('public.direct_feeds','SELECT')
		AND NOT EXISTS (SELECT FROM unnest(ARRAY['public.feeds','public.discovery_origins','public.discoveries',
			'public.feed_seen','public.feed_keys','public.subscriptions','public.subscription_seen']::regclass[]) t
			WHERE NOT has_table_privilege(t,'DELETE') OR NOT has_table_privilege(t,'SELECT')),
		a.attnum IS NOT NULL, coalesce(a.atttypid='text'::regtype AND c.contype='c' AND c.convalidated AND c.conenforced
		AND c.conkey=ARRAY[a.attnum] AND pg_get_expr(c.conbin,c.conrelid)=$1,false)
		FROM public.library_meta LEFT JOIN pg_catalog.pg_attribute a ON a.attrelid='public.discoveries'::regclass
		AND a.attname='reaction' AND NOT a.attisdropped
		LEFT JOIN pg_catalog.pg_constraint c ON c.conrelid='public.discoveries'::regclass AND c.conname='discovery_reaction_v1'
		WHERE singleton`, `(reaction = ANY (ARRAY['like'::text, 'dislike'::text]))`).Scan(&writable, &column, &checked)
	if err != nil || !writable || column != checked {
		return false, ErrDatabase
	}
	return column, nil
}

func (l *Library) PreviewFeedDeletion(ctx context.Context, id int64) (store.FeedDeletion, error) {
	if id <= 0 {
		return store.FeedDeletion{}, store.ErrInvalid
	}
	var p feedDeletionPlan
	err := l.readSnapshot(ctx, func(tx pgx.Tx) error {
		return p.calculate(ctx, tx, l.id, id)
	})
	return p.result(ctx, err)
}

func (l *Library) DeleteFeed(ctx context.Context, id int64, fingerprint string) (store.FeedDeletion, error) {
	if id <= 0 || len(fingerprint) != 2*sha256.Size {
		return store.FeedDeletion{}, store.ErrInvalid
	}
	if _, err := hex.DecodeString(fingerprint); err != nil {
		return store.FeedDeletion{}, store.ErrInvalid
	}
	var p feedDeletionPlan
	var committing bool
	err := l.writeWithLockTimeout(ctx, 2*time.Second, func(tx pgx.Tx) error {
		if err := p.calculate(ctx, tx, l.id, id); err != nil {
			return err
		}
		if p.Fingerprint != fingerprint {
			return store.ErrConflict
		}
		if err := p.apply(ctx, tx); err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		committing = true
		return nil
	})
	if committing && err != nil {
		return store.FeedDeletion{}, store.ErrCommitUnknown
	}
	return p.result(ctx, err)
}

type feedDeletionPlan struct {
	store.FeedDeletion
	all, remove, detach   []int64
	history, retained     []byte
	subscriptionID        int64
	reactions, sharedFeed bool
}

func (p *feedDeletionPlan) result(ctx context.Context, err error) (store.FeedDeletion, error) {
	if err == nil {
		return p.FeedDeletion, nil
	}
	if !errors.Is(err, store.ErrNotFound) && !errors.Is(err, store.ErrConflict) && !errors.Is(err, context.DeadlineExceeded) {
		err = cmp.Or(ctx.Err(), ErrDatabase)
	}
	return store.FeedDeletion{}, err
}

func (p *feedDeletionPlan) calculate(ctx context.Context, tx pgx.Tx, installation string, id int64) error {
	reactions, err := feedDeletionMode(ctx, tx)
	if err != nil {
		return err
	}
	p.ID, p.reactions = id, reactions
	var retired bool
	err = tx.QueryRow(ctx, `SELECT `+feedName+`,f.host,f.state='retired',f.subscription_id,
		EXISTS(SELECT FROM public.subscriptions WHERE feed_id=$1 AND source_id IS NOT NULL)
		FROM public.direct_feeds f WHERE f.feed_id=$1`, id).Scan(&p.Name, &p.Host, &retired, &p.subscriptionID, &p.sharedFeed)
	if errors.Is(err, pgx.ErrNoRows) {
		return store.ErrNotFound
	}
	if err != nil {
		return err
	}
	if !retired {
		return store.ErrConflict
	}
	h := sha256.New()
	h.Write(fmt.Appendf(nil, "feed-deletion:q1:v2:%s:%t:%t\n", installation, reactions, p.sharedFeed))
	if err := p.discoveries(ctx, tx, h); err != nil {
		return err
	}
	if err := p.feedRows(ctx, tx, false); err != nil {
		return err
	}
	h.Write(p.history)
	p.Fingerprint = hex.EncodeToString(h.Sum(nil))
	return nil
}

// До записи берём только ID с реальной связью А. После — тот же набор ID,
// даже когда у находки больше нет связей. Сверяем все поля, кроме самого флага.
func (p *feedDeletionPlan) discoveries(ctx context.Context, tx pgx.Tx, fingerprint hash.Hash) error {
	where := `d.discovery_id IN (SELECT discovery_id FROM public.discovery_origins WHERE subscription_id=$1)`
	args := []any{p.subscriptionID}
	if fingerprint == nil {
		where = `d.discovery_id=ANY($2)`
		args = append(args, p.all)
	}
	reactionSQL := `NULL::text`
	if p.reactions {
		reactionSQL = `d.reaction`
	}
	rows, err := tx.Query(ctx, `SELECT d.discovery_id,d.origin_removed,d.decision,d.article_id IS NOT NULL,`+reactionSQL+`,
		(to_jsonb(d)-'origin_removed')::text,
		(SELECT jsonb_agg(o ORDER BY o.subscription_id)::text FROM public.discovery_origins o WHERE o.discovery_id=d.discovery_id AND o.subscription_id<>$1)
		FROM public.discoveries d WHERE `+where+` ORDER BY d.discovery_id`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	retained := sha256.New()
	for rows.Next() {
		var id int64
		var flag, article bool
		var decision string
		var reaction *string
		var body, others []byte
		if err := rows.Scan(&id, &flag, &decision, &article, &reaction, &body, &others); err != nil {
			return err
		}
		if reaction != nil && *reaction != "like" && *reaction != "dislike" {
			return ErrDatabase
		}
		if fingerprint == nil {
			if flag != (others == nil) {
				return store.ErrConflict
			}
		} else {
			if flag {
				return store.ErrConflict
			}
			feedHashRow(fingerprint, body)
			feedHashRow(fingerprint, others)
			p.all = append(p.all, id)
			p.Total++
			switch {
			case others != nil:
				p.Shared++
			case article:
				p.KeptArticle++
			case decision == "skipped":
				p.KeptSkipped++
			case reaction != nil:
				p.KeptReaction++
			case decision == "new":
				p.Removed++
				p.remove = append(p.remove, id)
				continue
			default:
				return store.ErrConflict
			}
			if others == nil {
				p.detach = append(p.detach, id)
			}
		}
		feedHashRow(retained, body)
		feedHashRow(retained, others)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if fingerprint != nil {
		p.retained = retained.Sum(nil)
	} else if !slices.Equal(p.retained, retained.Sum(nil)) {
		return store.ErrConflict
	}
	return nil
}

func (p *feedDeletionPlan) apply(ctx context.Context, tx pgx.Tx) error {
	if err := p.feedRows(ctx, tx, true); err != nil {
		return err
	}
	return p.discoveries(ctx, tx, nil)
}

// Разделитель не встречается в JSON: переводы строк в text экранированы.
func feedHashRow(h hash.Hash, row []byte) {
	h.Write(row)
	h.Write([]byte{'\n'})
}

// Сравниваем с расчётом фактический RETURNING в порядке первичного ключа,
// включая даты связей, все GUID, наблюдения, ревизию и url_digest подписки.
func (p *feedDeletionPlan) feedRows(ctx context.Context, tx pgx.Tx, deleting bool) error {
	h := sha256.New()
	collect := func(table, order, where string, remove bool, args ...any) (int64, error) {
		sql := `SELECT * FROM public.` + table + ` WHERE ` + where
		if deleting && remove {
			sql = `DELETE FROM public.` + table + ` WHERE ` + where + ` RETURNING *`
		}
		rows, err := tx.Query(ctx, `WITH affected AS (`+sql+`) SELECT to_jsonb(a)::text FROM affected a ORDER BY `+order, args...)
		if err != nil {
			return 0, err
		}
		defer rows.Close()
		for rows.Next() {
			feedHashRow(h, rows.RawValues()[0])
		}
		return rows.CommandTag().RowsAffected(), rows.Err()
	}
	direct := func(table, order string) (int64, error) {
		return collect(table, order, `subscription_id=$1`, true, p.subscriptionID)
	}
	n, err := direct("discovery_origins", "discovery_id")
	if err != nil {
		return err
	}
	if n != p.Total {
		return store.ErrConflict
	}
	if deleting {
		if err := changeDiscoveries(ctx, tx, `DELETE FROM public.discoveries`, p.remove); err != nil {
			return err
		}
		if err := changeDiscoveries(ctx, tx, `UPDATE public.discoveries SET origin_removed=true`, p.detach); err != nil {
			return err
		}
	}
	if p.Observations, err = direct("subscription_seen", "identity_digest"); err != nil {
		return err
	}
	n, err = direct("subscriptions", "subscription_id")
	if err != nil {
		return err
	}
	if n != 1 {
		return store.ErrConflict
	}
	// Даже архивный раздел сохраняет общую историю ленты. Сверяем её без удаления.
	if p.sharedFeed {
		const others = `feed_id=$1 AND subscription_id<>$2`
		if _, err := collect("subscriptions", "subscription_id", others, false, p.ID, p.subscriptionID); err != nil {
			return err
		}
		if _, err := collect("subscription_seen", "subscription_id,identity_digest", others, false, p.ID, p.subscriptionID); err != nil {
			return err
		}
	}
	if _, err := collect("feed_keys", "item_key_digest", `feed_id=$1`, !p.sharedFeed, p.ID); err != nil {
		return err
	}
	if _, err := collect("feed_seen", "identity_digest", `feed_id=$1`, !p.sharedFeed, p.ID); err != nil {
		return err
	}
	n, err = collect("feeds", "feed_id", `feed_id=$1`, !p.sharedFeed, p.ID)
	if err != nil {
		return err
	}
	if n != 1 {
		return store.ErrConflict
	}
	if !deleting {
		p.history = h.Sum(nil)
	} else if !slices.Equal(p.history, h.Sum(nil)) {
		return store.ErrConflict
	}
	return nil
}

func changeDiscoveries(ctx context.Context, tx pgx.Tx, statement string, ids []int64) error {
	if len(ids) == 0 {
		return nil
	}
	rows, err := tx.Query(ctx, statement+` WHERE discovery_id=ANY($1) RETURNING discovery_id`, ids)
	if err != nil {
		return err
	}
	changed, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return err
	}
	slices.Sort(changed)
	if !slices.Equal(ids, changed) {
		return store.ErrConflict
	}
	return nil
}
