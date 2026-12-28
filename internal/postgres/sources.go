package postgres

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jtprogru/afterlink/internal/feeds"
	"github.com/jtprogru/afterlink/internal/httpclient"
	"github.com/jtprogru/afterlink/internal/store"
)

func sectionChanged(tag pgconn.CommandTag, err error) error {
	if err == nil && tag.RowsAffected() != 1 {
		return store.ErrConflict
	}
	return err
}

func (l *Library) RegisterSource(ctx context.Context, in store.SourceInput) (int64, error) {
	var id int64
	err := l.write(ctx, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `INSERT INTO public.sources(name,home_url,question,host,path_prefix)
			VALUES ($1,$2,$3,$4,$5) RETURNING source_id`, in.Name, in.HomeURL, in.Question, in.Host, in.PathPrefix).Scan(&id)
		if err != nil || in.FeedURL == "" {
			return err
		}
		return attachSection(ctx, tx, id, in.FeedURL, in.IntervalMinutes)
	})
	if err != nil {
		return 0, err
	}
	return id, nil
}

func attachSection(ctx context.Context, tx pgx.Tx, id int64, raw string, interval int) error {
	u, err := feeds.NormalizeURL(raw)
	if err != nil || feeds.IsBlogMask(raw) || !validFeedSettings("", interval) {
		return store.ErrInvalid
	}
	address := u.String()
	// Персональные параметры допустимы только для прямой подписки.
	if _, err := httpclient.ValidateURL(address); err != nil {
		return store.ErrInvalid
	}
	feed, created, err := findOrCreateFeed(ctx, tx, u.Host, address, interval)
	if err != nil {
		return err
	}
	err = sectionChanged(tx.Exec(ctx, `INSERT INTO public.subscriptions AS s(feed_id,source_id) VALUES ($1,$2)
		ON CONFLICT(feed_id,source_id) DO UPDATE SET state='paused',revision=s.revision+1 WHERE s.state='retired'`, feed, id))
	if err != nil || created {
		return err
	}
	return sectionChanged(tx.Exec(ctx, `UPDATE public.feeds SET `+invalidateFeed+`,url=$2 WHERE feed_id=$1`, feed, address))
}

func (l *Library) AttachFeed(ctx context.Context, id, revision int64, raw string, interval int) error {
	return l.write(ctx, func(tx pgx.Tx) error {
		if err := sectionChanged(tx.Exec(ctx, `UPDATE public.sources SET revision=revision+1 WHERE source_id=$1 AND revision=$2`, id, revision)); err != nil {
			return err
		}
		return attachSection(ctx, tx, id, raw, interval)
	})
}

func (l *Library) UpdateSource(ctx context.Context, id, revision int64, in store.SourceInput, now int64) error {
	return l.write(ctx, func(tx pgx.Tx) error {
		var changed bool
		err := tx.QueryRow(ctx, `UPDATE public.sources SET name=$3,home_url=$4,question=$5,host=$6,path_prefix=$7,revision=revision+1
			WHERE source_id=$1 AND revision=$2 RETURNING (old.host,old.path_prefix)<>(new.host,new.path_prefix)`,
			id, revision, in.Name, in.HomeURL, in.Question, in.Host, in.PathPrefix).Scan(&changed)
		if errors.Is(err, pgx.ErrNoRows) {
			return store.ErrConflict
		}
		if err != nil || !changed {
			return err
		}
		// Старая форма включения на паузе тоже не должна примениться к новой области.
		_, err = tx.Exec(ctx, `WITH priming AS (
			UPDATE public.subscriptions SET state='priming',revision=revision+1,enabled_at=$2,baseline_at=NULL
			WHERE source_id=$1 AND state IN ('priming','active') RETURNING feed_id)
			UPDATE public.feeds SET `+invalidateFeed+`,
			next_poll_at=CASE WHEN feed_id IN (SELECT feed_id FROM priming) THEN $2 ELSE next_poll_at END
			WHERE feed_id IN (SELECT feed_id FROM public.subscriptions WHERE source_id=$1 AND state!='retired')`, id, now)
		return err
	})
}

// Форма раздела передаёт номер подписки, но ревизию общей ленты.
func (l *Library) ChangeSubscription(ctx context.Context, id, revision int64, action string, now int64) error {
	return l.write(ctx, func(tx pgx.Tx) error {
		var next, condition string
		switch action {
		case "enable":
			next, condition = "priming", `state='paused'`
		case "pause":
			next, condition = "paused", `state IN ('priming','active')`
		case "retire":
			next, condition = "retired", `state!='retired'`
		default:
			return store.ErrConflict
		}
		var feed int64
		err := tx.QueryRow(ctx, `UPDATE public.subscriptions SET state=$2,revision=revision+1,
			enabled_at=CASE WHEN $2='priming' THEN $3 ELSE enabled_at END,
			baseline_at=CASE WHEN $2='priming' THEN NULL ELSE baseline_at END
			WHERE subscription_id=$1 AND source_id IS NOT NULL AND `+condition+` RETURNING feed_id`, id, next, now).Scan(&feed)
		if errors.Is(err, pgx.ErrNoRows) {
			return store.ErrConflict
		}
		if err != nil {
			return err
		}
		return sectionChanged(tx.Exec(ctx, `UPDATE public.feeds SET `+invalidateFeed+`,`+retainFeedURL+`,
			next_poll_at=CASE WHEN $3 THEN $4 ELSE next_poll_at END WHERE feed_id=$1 AND revision=$2`, feed, revision, next == "priming", now))
	})
}

const sectionFeed = `feed_id=$1 AND revision=$2 AND EXISTS (
	SELECT FROM public.subscriptions WHERE feed_id=$1 AND source_id IS NOT NULL AND state!='retired')`

func (l *Library) SetFeedInterval(ctx context.Context, id, revision int64, minutes int) error {
	if !validFeedSettings("", minutes) {
		return store.ErrInvalid
	}
	return l.write(ctx, func(tx pgx.Tx) error {
		return sectionChanged(tx.Exec(ctx, `UPDATE public.feeds SET `+invalidateFeed+`,interval_minutes=$3,
			next_poll_at=CASE WHEN last_success_at IS NOT NULL AND error_code IS NULL
			AND EXISTS (SELECT FROM public.subscriptions WHERE feed_id=$1 AND state='active')
			AND NOT EXISTS (SELECT FROM public.subscriptions WHERE feed_id=$1 AND state='priming')
			THEN last_success_at+$3*60000 ELSE next_poll_at END WHERE `+sectionFeed, id, revision, minutes))
	})
}

func (l *Library) UnblockFeed(ctx context.Context, id, revision int64) error {
	return l.write(ctx, func(tx pgx.Tx) error {
		return sectionChanged(tx.Exec(ctx, `UPDATE public.feeds SET `+invalidateFeed+`,blocked_reason=NULL
			WHERE `+sectionFeed+` AND blocked_reason IS NOT NULL`, id, revision))
	})
}

func (l *Library) SourceRules(ctx context.Context) ([]store.SourceRule, error) {
	if err := l.checkBinding(ctx); err != nil {
		return nil, err
	}
	// Для архива feeds.SourceRules нужен только хост, даже если у ленты ещё есть адрес.
	rows, err := l.conn.Query(ctx, `WITH related AS (
		SELECT f.feed_id,string_agg(`+feedName+`||' (#'||f.subscription_id||')',', ' ORDER BY f.subscription_id) AS shared
		FROM public.subscription_labels f JOIN public.subscriptions USING(subscription_id) WHERE state!='retired' GROUP BY f.feed_id)
		SELECT s.source_id,s.revision,s.name,s.home_url,s.question,s.host,s.path_prefix,
		coalesce(u.subscription_id,0),coalesce(u.state,''),coalesce(f.feed_id,0),coalesce(f.revision,0),
		coalesce(CASE WHEN u.state='retired' THEN 'https://'||f.host ELSE f.url END,''),coalesce(f.interval_minutes,0),
		coalesce(f.format,''),coalesce(f.last_attempt_at,0),coalesce(f.last_success_at,0),coalesce(f.next_poll_at,0),
		coalesce(f.retry_at,0),coalesce(f.error_count,0),coalesce(f.error_code,''),coalesce(f.blocked_reason,''),
		coalesce(f.summary,''),coalesce(u.baseline_at,0),coalesce(r.shared,'')
		FROM public.sources s LEFT JOIN public.subscriptions u USING(source_id)
		LEFT JOIN public.feeds f USING(feed_id) LEFT JOIN related r USING(feed_id)
		ORDER BY s.source_id DESC,u.subscription_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var rules []store.SourceRule
	for rows.Next() {
		var rule store.SourceRule
		var sub store.Subscription
		if err := rows.Scan(&rule.ID, &rule.Revision, &rule.Name, &rule.HomeURL, &rule.Question, &rule.Host, &rule.PathPrefix,
			&sub.ID, &sub.State, &sub.FeedID, &sub.Revision, &sub.URL, &sub.IntervalMinutes, &sub.Format, &sub.LastAttempt,
			&sub.LastSuccess, &sub.Next, &sub.Retry, &sub.ErrorCount, &sub.Error, &sub.Blocked, &sub.Summary, &sub.Baseline, &sub.Shared); err != nil {
			return nil, err
		}
		if len(rules) == 0 || rules[len(rules)-1].ID != rule.ID {
			rules = append(rules, rule)
		}
		if sub.ID != 0 {
			last := &rules[len(rules)-1]
			last.Subscriptions = append(last.Subscriptions, sub)
		}
	}
	return rules, rows.Err()
}

func (l *Library) FeedRateLimits(ctx context.Context, now int64) (map[string]int64, error) {
	if err := l.checkBinding(ctx); err != nil {
		return nil, err
	}
	rows, err := l.conn.Query(ctx, `SELECT key,until FROM public.http_limits WHERE reason='rate_limit' AND until>$1`, now)
	if err != nil {
		return nil, err
	}
	limits := make(map[string]int64)
	var group string
	var until int64
	_, err = pgx.ForEachRow(rows, []any{&group, &until}, func() error {
		limits[group] = until
		return nil
	})
	return limits, err
}
