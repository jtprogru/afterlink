package postgres

import (
	"context"
	"crypto/rand"
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jtprogru/afterlink/internal/feeds"
	"github.com/jtprogru/afterlink/internal/store"
)

// Старые версии принимали адрес раздела за ленту. Те же условия, что у feeds.IsBlogMask.
const feedMask = `(right(url,2)='/*' AND strpos(url,'?')=0)`

func validFeedSettings(name string, interval int) bool {
	return interval >= 5 && interval <= 1440 && len(name) <= 512 && utf8.ValidString(name) && !strings.ContainsFunc(name, unicode.IsControl)
}

func (l *Library) AddFeed(ctx context.Context, name, raw string, interval int) (int64, bool, error) {
	return l.CreateFeed(ctx, name, raw, interval, nil)
}

// CreateFeed сразу включает новую подписку, если указано время включения. Дубль не меняет.
func (l *Library) CreateFeed(ctx context.Context, name, raw string, interval int, enabledAt *int64) (int64, bool, error) {
	if interval == 0 {
		interval = 30
	}
	name = strings.TrimSpace(name)
	u, err := feeds.NormalizeURL(raw)
	if err != nil || feeds.IsBlogMask(raw) || !validFeedSettings(name, interval) {
		return 0, false, store.ErrInvalid
	}
	address := u.String()
	digest := feeds.Digest(address)
	var id int64
	var inserted bool
	err = l.write(ctx, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `INSERT INTO public.feeds(name,host,url_digest,url,interval_minutes,state,enabled_at,next_poll_at)
			VALUES ($1,$2,$3,$4,$5,CASE WHEN $6::bigint IS NULL THEN 'paused' ELSE 'priming' END,$6,coalesce($6,0))
			ON CONFLICT(url_digest) DO NOTHING RETURNING feed_id`,
			name, u.Host, digest, address, interval, enabledAt).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			err = tx.QueryRow(ctx, `SELECT feed_id FROM public.feeds WHERE url_digest=$1 AND host=$2 AND (url IS NULL OR url=$3)`,
				digest, u.Host, address).Scan(&id)
			if errors.Is(err, pgx.ErrNoRows) {
				return store.ErrConflict
			}
			return err
		}
		inserted = err == nil
		return err
	})
	if err != nil {
		return 0, false, err
	}
	return id, inserted, nil
}

// Смена ревизии отзывает аренду, но не отменяет уже разрешённую попытку и её отсрочку.
func (l *Library) changeFeed(ctx context.Context, id, revision int64, fields, condition string, args ...any) error {
	return l.write(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE public.feeds SET revision=revision+1,lease_token=NULL,lease_until=NULL,`+fields+`
			WHERE feed_id=$1 AND revision=$2 AND `+condition, append([]any{id, revision}, args...)...)
		if err == nil && tag.RowsAffected() != 1 {
			return store.ErrConflict
		}
		return err
	})
}

func (l *Library) ControlFeed(ctx context.Context, id, revision int64, action string, now int64) error {
	switch action {
	case "enable":
		return l.changeFeed(ctx, id, revision, `state='priming',enabled_at=$3,baseline_at=NULL,next_poll_at=$3`, `state='paused' AND NOT `+feedMask, now)
	case "pause":
		return l.changeFeed(ctx, id, revision, `state='paused'`, `state IN ('priming','active')`)
	case "retire":
		return l.changeFeed(ctx, id, revision, `state='retired',url=NULL`, `state!='retired'`)
	case "unblock":
		return l.changeFeed(ctx, id, revision, `blocked_reason=NULL`, `state!='retired' AND blocked_reason IS NOT NULL`)
	default:
		return store.ErrInvalid
	}
}

func (l *Library) EditFeed(ctx context.Context, id, revision int64, name string, interval int) error {
	name = strings.TrimSpace(name)
	if !validFeedSettings(name, interval) {
		return store.ErrInvalid
	}
	return l.changeFeed(ctx, id, revision, `name=$3,interval_minutes=$4,
		next_poll_at=CASE WHEN state='active' AND last_success_at IS NOT NULL AND error_code IS NULL
		THEN last_success_at+$4*60000 ELSE next_poll_at END`, `true`, name, interval)
}

// ReplaceFeed сохраняет историю за прежним URL. При совпадении с отменённой
// подпиской восстанавливаем её с собственными настройками, не смешивая истории.
func (l *Library) ReplaceFeed(ctx context.Context, id, revision int64, raw string) (int64, error) {
	u, err := feeds.NormalizeURL(raw)
	if err != nil || feeds.IsBlogMask(raw) {
		return 0, store.ErrInvalid
	}
	address := u.String()
	var target int64
	err = l.write(ctx, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `WITH retired AS (
			UPDATE public.feeds SET state='retired',url=NULL,revision=revision+1,lease_token=NULL,lease_until=NULL
			WHERE feed_id=$1 AND revision=$2 AND state!='retired' AND url_digest<>$3
			RETURNING name,interval_minutes
		) INSERT INTO public.feeds AS f(name,interval_minutes,url_digest,host,url)
			SELECT name,interval_minutes,$3,$4,$5 FROM retired
			ON CONFLICT(url_digest) DO UPDATE SET state='paused',url=excluded.url,revision=f.revision+1
			WHERE f.state='retired' AND f.host=excluded.host RETURNING feed_id`,
			id, revision, feeds.Digest(address), u.Host, address).Scan(&target)
		if errors.Is(err, pgx.ErrNoRows) {
			return store.ErrConflict
		}
		return err
	})
	if err != nil {
		return 0, err
	}
	return target, nil
}

func (l *Library) RestoreFeed(ctx context.Context, id, revision int64, raw string) error {
	u, err := feeds.NormalizeURL(raw)
	if err != nil || feeds.IsBlogMask(raw) {
		return store.ErrInvalid
	}
	address := u.String()
	return l.changeFeed(ctx, id, revision, `state='paused',url=$3`, `state='retired' AND host=$4 AND url_digest=$5`,
		address, u.Host, feeds.Digest(address))
}

func (l *Library) DueFeeds(ctx context.Context, now int64) ([]int64, error) {
	if err := l.checkBinding(ctx); err != nil {
		return nil, err
	}
	rows, err := l.conn.Query(ctx, `SELECT feed_id FROM public.feeds
		WHERE state IN ('priming','active') AND blocked_reason IS NULL AND (lease_until IS NULL OR lease_until<=$1)
		AND NOT `+feedMask+` AND coalesce(retry_at,next_poll_at)<=$1 ORDER BY coalesce(retry_at,next_poll_at),feed_id`, now)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[int64])
}

// Нулевая ревизия — опрос по расписанию. Ручная проверка обходит только обычный срок.
func (l *Library) ClaimFeed(ctx context.Context, id, revision int64, clock func() time.Time, ttl time.Duration, maxAttempts int) (store.FeedLease, error) {
	if clock == nil || ttl.Milliseconds() <= 0 || maxAttempts < 1 || maxAttempts > 8 {
		return store.FeedLease{}, store.ErrInvalid
	}
	f := store.FeedLease{ID: id}
	err := l.write(ctx, func(tx pgx.Tx) error {
		var last int64
		err := tx.QueryRow(ctx, `SELECT revision,url,host,url_digest,state='priming',enabled_at,interval_minutes*60000,
			attempts,coalesce(etag,''),coalesce(last_modified,''),coalesce(last_attempt_at,0),
			greatest(lease_until,coalesce(retry_at,CASE WHEN $2::bigint=0 THEN next_poll_at ELSE 0 END))
			FROM public.feeds WHERE feed_id=$1 AND ($2=0 OR revision=$2)
			AND state IN ('priming','active') AND blocked_reason IS NULL`, id, revision).Scan(
			&f.Revision, &f.URL, &f.Host, &f.URLDigest, &f.Priming, &f.EnabledAt, &f.Interval,
			&f.Attempts, &f.ETag, &f.Modified, &last, &f.Until)
		if errors.Is(err, pgx.ErrNoRows) {
			return store.ErrConflict
		}
		if err != nil {
			return err
		}
		if feeds.IsBlogMask(f.URL) {
			return store.ErrInvalid
		}
		now := clock().UnixMilli()
		if f.Until > now {
			return nil
		}
		// После сбоя или снижения лимита новая серия ждёт как минимум один интервал.
		if f.Attempts >= maxAttempts {
			f.Attempts = 0
			f.Until = max(f.Until, last+f.Interval)
			if _, err := tx.Exec(ctx, `UPDATE public.feeds SET attempts=0,retry_at=$2 WHERE feed_id=$1`, id, f.Until); err != nil {
				return err
			}
			if f.Until > now {
				return nil
			}
		}
		if f.Priming {
			f.ETag, f.Modified = "", ""
		}
		f.FinalAttempt = f.Attempts+1 >= maxAttempts
		f.Token = rand.Text()
		f.Until = now + ttl.Milliseconds()
		if f.Until <= now {
			return store.ErrInvalid
		}
		_, err = tx.Exec(ctx, `UPDATE public.feeds SET lease_token=$2,lease_until=$3 WHERE feed_id=$1`, id, f.Token, f.Until)
		return err
	})
	if err != nil {
		return store.FeedLease{}, err
	}
	return f, nil
}

const feedOwner = `feed_id=$1 AND revision=$2 AND lease_token=$3 AND lease_until>$4
	AND state IN ('priming','active') AND blocked_reason IS NULL`

func updateFeed(ctx context.Context, tx pgx.Tx, f store.FeedLease, now int64, fields string, args ...any) error {
	tag, err := tx.Exec(ctx, `UPDATE public.feeds SET `+fields+` WHERE `+feedOwner,
		append([]any{f.ID, f.Revision, f.Token, now}, args...)...)
	if err == nil && tag.RowsAffected() != 1 {
		return store.ErrLease
	}
	return err
}

func (l *Library) ReleaseFeed(ctx context.Context, f store.FeedLease) error {
	return l.write(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE public.feeds SET lease_token=NULL,lease_until=NULL WHERE feed_id=$1 AND lease_token=$2`, f.ID, f.Token)
		return err
	})
}

func (l *Library) FailFeed(ctx context.Context, f store.FeedLease, clock func() time.Time, reason string, blocked bool, retry int64, attempts int) (int64, error) {
	var due int64
	err := l.write(ctx, func(tx pgx.Tx) error {
		now := clock().UnixMilli()
		next := now + f.Interval
		due = next
		if retry != 0 {
			if attempts == 0 {
				retry = max(next, retry)
			}
			due = retry
		}
		return updateFeed(ctx, tx, f, now, `lease_token=NULL,lease_until=NULL,error_count=error_count+1,error_code=$5,
			blocked_reason=CASE WHEN $6 THEN $5 END,summary='',next_poll_at=$7,retry_at=nullif($8::bigint,0),
			attempts=$9,revision=revision+CASE WHEN $6 THEN 1 ELSE 0 END`, reason, blocked, next, retry, attempts)
	})
	return due, err
}
