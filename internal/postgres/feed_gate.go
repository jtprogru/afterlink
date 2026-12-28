package postgres

import (
	"context"
	"errors"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jtprogru/afterlink/internal/feeds"
	"github.com/jtprogru/afterlink/internal/httpclient"
	"github.com/jtprogru/afterlink/internal/store"
)

const saveSpacing = `INSERT INTO public.http_limits(key,until,reason) VALUES ($1,$2,'spacing')
	ON CONFLICT(key) DO UPDATE SET until=excluded.until,reason=excluded.reason`

const keepLongerLimit = ` ON CONFLICT(key) DO UPDATE SET until=greatest(h.until,excluded.until),
	reason=CASE WHEN h.until>excluded.until THEN h.reason ELSE excluded.reason END`

type feedGate struct {
	library *Library
	feed    store.FeedLease
}

func (l *Library) FeedGate(f store.FeedLease) httpclient.Gate {
	return feedGate{library: l, feed: f}
}

func (g feedGate) Reserve(ctx context.Context, groups []string, clock func() int64, spacing int64) (int64, error) {
	if clock == nil || spacing <= 0 {
		return 0, store.ErrInvalid
	}
	f := g.feed
	u, err := feeds.NormalizeURL(f.URL)
	if err != nil || u.String() != f.URL || u.Host != f.Host || feeds.Digest(f.URL) != f.URLDigest {
		return 0, httpclient.ErrUnsafe
	}
	if !slices.Equal(groups, feeds.PollGroups(f.Host, f.Scopes)) {
		return 0, store.ErrLease
	}
	var blocked int64
	err = g.library.write(ctx, func(tx pgx.Tx) error {
		now := clock()
		next := now + spacing
		if next <= now {
			return store.ErrInvalid
		}
		var until int64
		err := tx.QueryRow(ctx, `SELECT coalesce((SELECT max(until) FROM public.http_limits WHERE key=ANY($5::text[])),0)
			FROM public.feeds WHERE `+feedOwner+` AND host=$6 AND url_digest=$7 AND url=$8
			AND attempts=$9 AND lease_until=$10 AND interval_minutes*60000=$11 AND (retry_at IS NULL OR retry_at<=$4)`,
			f.ID, f.Revision, f.Token, now, groups, f.Host, f.URLDigest, f.URL, f.Attempts, f.Until, f.Interval).Scan(&until)
		if errors.Is(err, pgx.ErrNoRows) {
			return store.ErrLease
		}
		if err != nil {
			return err
		}
		if until > now {
			blocked = until
			return nil
		}
		if err := checkParticipants(ctx, tx, f); err != nil {
			return err
		}
		// При отмене GET ответ может не дойти до FailFeed.
		retry := f.Until
		if f.FinalAttempt {
			retry = max(retry, now+f.Interval)
		}
		if err := updateFeed(ctx, tx, f, now, `attempts=attempts+1,last_attempt_at=$4,retry_at=$5`, retry); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO public.http_limits(key,until,reason)
			SELECT key,$2,'spacing' FROM unnest($1::text[]) key
			ON CONFLICT(key) DO UPDATE SET until=excluded.until,reason=excluded.reason`, groups, next)
		return err
	})
	return blocked, err
}

func (g feedGate) Extend(ctx context.Context, groups []string, until int64) error {
	f := g.feed
	if !slices.Equal(groups, feeds.PollGroups(f.Host, f.Scopes)) {
		return store.ErrLease
	}
	// 429 относится к группе даже после отписки или смены владельца.
	return g.library.write(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `INSERT INTO public.http_limits AS h (key,until,reason)
			SELECT key,$2::bigint,'rate_limit' FROM public.feeds CROSS JOIN unnest($1::text[]) key
			WHERE feed_id=$3 AND host=$4 AND url_digest=$5`+keepLongerLimit,
			groups, until, f.ID, f.Host, f.URLDigest)
		if err == nil && tag.RowsAffected() != int64(len(groups)) {
			return store.ErrLease
		}
		return err
	})
}

type discoveryGate struct {
	library *Library
	group   string
}

// DiscoveryGate разделяет паузу с опросом лент, не требуя подписки на сайт.
func (l *Library) DiscoveryGate(host string) httpclient.Gate {
	u, err := httpclient.ValidateURL("https://" + host)
	if err != nil || u.Host != host {
		return discoveryGate{}
	}
	return discoveryGate{library: l, group: feeds.Group(host)}
}

func (g discoveryGate) check(groups []string) error {
	if len(groups) != 1 {
		return store.ErrInvalid
	}
	if g.group == "" {
		return httpclient.ErrUnsafe
	}
	if groups[0] != g.group {
		return store.ErrLease
	}
	return nil
}

func (g discoveryGate) Reserve(ctx context.Context, groups []string, clock func() int64, spacing int64) (int64, error) {
	if clock == nil || spacing <= 0 {
		return 0, store.ErrInvalid
	}
	if err := g.check(groups); err != nil {
		return 0, err
	}
	var blocked int64
	err := g.library.write(ctx, func(tx pgx.Tx) error {
		now := clock()
		next := now + spacing
		if next <= now {
			return store.ErrInvalid
		}
		var until int64
		if err := tx.QueryRow(ctx, `SELECT coalesce((SELECT until FROM public.http_limits WHERE key=$1),0)`, g.group).Scan(&until); err != nil {
			return err
		}
		if until > now {
			blocked = until
			return nil
		}
		_, err := tx.Exec(ctx, saveSpacing, g.group, next)
		return err
	})
	return blocked, err
}

func (g discoveryGate) Extend(ctx context.Context, groups []string, until int64) error {
	if err := g.check(groups); err != nil {
		return err
	}
	return g.library.write(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO public.http_limits AS h (key,until,reason)
			VALUES ($1,$2,'rate_limit')`+keepLongerLimit, g.group, until)
		return err
	})
}
