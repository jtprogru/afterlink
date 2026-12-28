package postgres

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/jtprogru/afterlink/internal/feeds"
	"github.com/jtprogru/afterlink/internal/store"
)

func (l *Library) Feeds(ctx context.Context) ([]store.DirectFeed, error) {
	var list []store.DirectFeed
	err := l.readSnapshot(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT key,until FROM public.http_limits WHERE reason='rate_limit'`)
		if err != nil {
			return err
		}
		limits := make(map[string]int64)
		var group string
		var until int64
		_, err = pgx.ForEachRow(rows, []any{&group, &until}, func() error {
			limits[group] = until
			return nil
		})
		if err != nil {
			return err
		}
		rows, err = tx.Query(ctx, `SELECT feed_id,subscription_id,revision,name,host,state,interval_minutes,coalesce(format,''),
			coalesce(enabled_at,0),coalesce(baseline_at,0),coalesce(last_attempt_at,0),coalesce(last_success_at,0),
			next_poll_at,coalesce(retry_at,0),coalesce(lease_until,0),attempts,error_count,
			coalesce(error_code,''),coalesce(blocked_reason,''),summary,coalesce(`+feedMask+`,false),
			ARRAY(SELECT src.host FROM public.subscriptions s JOIN public.sources src USING(source_id)
				WHERE s.feed_id=f.feed_id AND s.state IN ('active','priming'))
			FROM public.direct_feeds f ORDER BY feed_id`)
		if err != nil {
			return err
		}
		list, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (store.DirectFeed, error) {
			var f store.DirectFeed
			var hosts []string
			err := row.Scan(&f.ID, &f.SubscriptionID, &f.Revision, &f.Name, &f.Host, &f.State, &f.IntervalMinutes, &f.Format,
				&f.EnabledAt, &f.BaselineAt, &f.LastAttemptAt, &f.LastSuccessAt, &f.NextPollAt, &f.RetryAt,
				&f.LeaseUntil, &f.Attempts, &f.ErrorCount, &f.Error, &f.BlockedReason, &f.Summary, &f.URLMask, &hosts)
			f.LimitedUntil = limits[feeds.Group(f.Host)]
			for _, host := range hosts {
				f.LimitedUntil = max(f.LimitedUntil, limits[feeds.Group(host)])
			}
			return f, err
		})
		return err
	})
	if err != nil {
		return nil, err
	}
	return list, nil
}

// Status читает счётчики одним запросом, не раскрывая содержимое библиотеки.
func (l *Library) Status(ctx context.Context) (string, error) {
	if err := l.checkBinding(ctx); err != nil {
		return "", err
	}
	var report string
	err := l.conn.QueryRow(ctx, `SELECT concat_ws(' ',
		(SELECT concat_ws(' ', 'articles='||count(*), 'needs_check='||count(*) FILTER (WHERE needs_check)) FROM public.articles),
		'snapshots='||(SELECT count(*) FROM public.snapshots),
		'artifacts='||(SELECT count(*) FROM public.artifacts),
		'batches='||(SELECT count(*) FROM public.batches),
		'schedules='||(SELECT count(*) FROM public.schedules WHERE enabled),
		(SELECT concat_ws(' ', 'jobs='||count(*), 'attempts='||coalesce(sum(attempts),0),
			'queued='||count(*) FILTER (WHERE state='queued'),
			'running='||count(*) FILTER (WHERE state='running'),
			'retry_wait='||count(*) FILTER (WHERE state='retry_wait'),
			'succeeded='||count(*) FILTER (WHERE state='succeeded'),
			'failed='||count(*) FILTER (WHERE state='failed'),
			'cancelled='||count(*) FILTER (WHERE state='cancelled'))
			FROM (SELECT attempts, `+jobState+` AS state
				FROM public.jobs WHERE NOT superseded) j),
		(SELECT concat_ws(' ', 'outbox_pending='||count(*),
			'outbox_retry='||count(*) FILTER (WHERE attempts>0 AND (lease_until IS NULL OR lease_until<=statement_timestamp())))
			FROM public.outbox WHERE delivered_at IS NULL),
		(SELECT concat_ws(' ', 'feeds='||count(*),
			'feeds_paused='||count(*) FILTER (WHERE state='paused'),
			'feeds_priming='||count(*) FILTER (WHERE state='priming'),
			'feeds_active='||count(*) FILTER (WHERE state='active'),
			'feeds_retired='||count(*) FILTER (WHERE state='retired'),
			'feeds_blocked='||count(*) FILTER (WHERE blocked_reason IS NOT NULL)) FROM public.subscriptions JOIN public.feeds USING(feed_id)),
		(SELECT concat_ws(' ', 'discoveries='||count(*),
			'discoveries_new='||count(*) FILTER (WHERE article_id IS NULL AND decision='new'),
			'discoveries_skipped='||count(*) FILTER (WHERE article_id IS NULL AND decision='skipped'),
			'discoveries_saved='||count(article_id)) FROM public.discoveries)
	)`).Scan(&report)
	return report, err
}
