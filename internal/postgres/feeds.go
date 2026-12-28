package postgres

import (
	"context"
	"crypto/rand"
	"errors"
	"slices"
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
	var id int64
	var inserted bool
	err = l.write(ctx, func(tx pgx.Tx) error {
		var err error
		id, inserted, err = addDirect(ctx, tx, name, u.Host, u.String(), interval, enabledAt, false)
		return err
	})
	if err != nil {
		return 0, false, err
	}
	return id, inserted, nil
}

// Под блокировкой library_meta повторная регистрация не расходует номер ленты.
func findOrCreateFeed(ctx context.Context, tx pgx.Tx, host, address string, interval int) (int64, bool, error) {
	var id int64
	var matches bool
	digest := feeds.Digest(address)
	err := tx.QueryRow(ctx, `SELECT feed_id,host=$2 AND (url IS NULL OR url=$3) FROM public.feeds WHERE url_digest=$1`, digest, host, address).Scan(&id, &matches)
	if errors.Is(err, pgx.ErrNoRows) {
		err = tx.QueryRow(ctx, `INSERT INTO public.feeds(host,url_digest,url,interval_minutes) VALUES ($1,$2,$3,$4) RETURNING feed_id`, host, digest, address, interval).Scan(&id)
		return id, true, err
	}
	if err == nil && !matches {
		return 0, false, store.ErrConflict
	}
	return id, false, err
}

func addDirect(ctx context.Context, tx pgx.Tx, name, host, address string, interval int, enabledAt *int64, replacing bool) (int64, bool, error) {
	id, created, err := findOrCreateFeed(ctx, tx, host, address, interval)
	if err != nil {
		return 0, false, err
	}
	var state string
	err = tx.QueryRow(ctx, `SELECT state FROM public.subscriptions WHERE feed_id=$1 AND source_id IS NULL`, id).Scan(&state)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		_, err = tx.Exec(ctx, `INSERT INTO public.subscriptions(feed_id,name,state,enabled_at)
			VALUES ($1,$2,CASE WHEN $3::bigint IS NULL THEN 'paused' ELSE 'priming' END,$3)`, id, name, enabledAt)
	case err != nil:
		return 0, false, err
	case !replacing:
		return id, false, nil
	case state != "retired":
		return 0, false, store.ErrConflict
	default:
		_, err = tx.Exec(ctx, `UPDATE public.subscriptions SET state='paused',revision=revision+1 WHERE feed_id=$1 AND source_id IS NULL`, id)
	}
	if err != nil {
		return 0, false, err
	}
	_, err = tx.Exec(ctx, `UPDATE public.feeds SET url=$2,next_poll_at=coalesce($3,next_poll_at),
		revision=revision+CASE WHEN $4 THEN 0 ELSE 1 END,lease_token=NULL,lease_until=NULL WHERE feed_id=$1`, id, address, enabledAt, created)
	return id, true, err
}

// Смена ревизии отзывает аренду, но не отменяет уже разрешённую попытку и её отсрочку.
const invalidateFeed = `revision=revision+1,lease_token=NULL,lease_until=NULL`
const retainFeedURL = `url=CASE WHEN EXISTS (SELECT FROM public.subscriptions WHERE feed_id=$1 AND state!='retired') THEN url END`

func changeDirect(ctx context.Context, tx pgx.Tx, id, revision int64, settings, condition, shared string, args ...any) error {
	if settings != "" {
		settings = "," + settings
	}
	if shared != "" {
		shared = "," + shared
	}
	tag, err := tx.Exec(ctx, `WITH changed AS (
		UPDATE public.subscriptions SET revision=revision+1`+settings+`
		WHERE feed_id=$1 AND source_id IS NULL AND `+condition+` RETURNING feed_id)
		UPDATE public.feeds SET `+invalidateFeed+shared+` WHERE feed_id=$1 AND revision=$2 AND EXISTS (SELECT FROM changed)`,
		append([]any{id, revision}, args...)...)
	if err == nil && tag.RowsAffected() != 1 {
		return store.ErrConflict
	}
	return err
}

func retireDirect(ctx context.Context, tx pgx.Tx, id, revision int64) error {
	if err := changeDirect(ctx, tx, id, revision, `state='retired'`, `state!='retired'`, ""); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `UPDATE public.feeds SET `+retainFeedURL+` WHERE feed_id=$1`, id)
	return err
}

func (l *Library) ControlFeed(ctx context.Context, id, revision int64, action string, now int64) error {
	return l.write(ctx, func(tx pgx.Tx) error {
		switch action {
		case "enable":
			return changeDirect(ctx, tx, id, revision, `state='priming',enabled_at=$3,baseline_at=NULL`, `state='paused' AND EXISTS (SELECT FROM public.feeds WHERE feed_id=$1 AND NOT `+feedMask+`)`, `next_poll_at=$3`, now)
		case "pause":
			return changeDirect(ctx, tx, id, revision, `state='paused'`, `state IN ('priming','active')`, "")
		case "retire":
			return retireDirect(ctx, tx, id, revision)
		case "unblock":
			return changeDirect(ctx, tx, id, revision, "", `state!='retired' AND EXISTS (SELECT FROM public.feeds WHERE feed_id=$1 AND blocked_reason IS NOT NULL)`, `blocked_reason=NULL`)
		default:
			return store.ErrInvalid
		}
	})
}

func (l *Library) EditFeed(ctx context.Context, id, revision int64, name string, interval int) error {
	name = strings.TrimSpace(name)
	if !validFeedSettings(name, interval) {
		return store.ErrInvalid
	}
	return l.write(ctx, func(tx pgx.Tx) error {
		return changeDirect(ctx, tx, id, revision, `name=$3`, `true`, `interval_minutes=$4,
			next_poll_at=CASE WHEN last_success_at IS NOT NULL AND error_code IS NULL
			AND EXISTS (SELECT FROM public.subscriptions WHERE feed_id=$1 AND state='active')
			AND NOT EXISTS (SELECT FROM public.subscriptions WHERE feed_id=$1 AND state='priming')
			THEN last_success_at+$4*60000 ELSE next_poll_at END`, name, interval)
	})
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
		var name string
		var interval int
		err := tx.QueryRow(ctx, `SELECT name,interval_minutes FROM public.direct_feeds
			WHERE feed_id=$1 AND revision=$2 AND state!='retired' AND url_digest<>$3`, id, revision, feeds.Digest(address)).Scan(&name, &interval)
		if errors.Is(err, pgx.ErrNoRows) {
			return store.ErrConflict
		}
		if err != nil {
			return err
		}
		if err := retireDirect(ctx, tx, id, revision); err != nil {
			return err
		}
		target, _, err = addDirect(ctx, tx, name, u.Host, address, interval, nil, true)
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
	return l.write(ctx, func(tx pgx.Tx) error {
		return changeDirect(ctx, tx, id, revision, `state='paused'`, `state='retired' AND EXISTS
			(SELECT FROM public.feeds WHERE feed_id=$1 AND host=$4 AND url_digest=$5 AND (url IS NULL OR url=$3))`, `url=$3`, address, u.Host, feeds.Digest(address))
	})
}

func (l *Library) DueFeeds(ctx context.Context, now int64) ([]int64, error) {
	if err := l.checkBinding(ctx); err != nil {
		return nil, err
	}
	rows, err := l.conn.Query(ctx, `SELECT feed_id FROM public.feeds f
		WHERE url IS NOT NULL AND EXISTS (SELECT FROM public.subscriptions s WHERE s.feed_id=f.feed_id AND state IN ('priming','active'))
		AND blocked_reason IS NULL AND (lease_until IS NULL OR lease_until<=$1)
		AND NOT `+feedMask+` AND coalesce(retry_at,next_poll_at)<=$1 ORDER BY coalesce(retry_at,next_poll_at),feed_id`, now)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[int64])
}

func loadParticipants(ctx context.Context, tx pgx.Tx, f *store.FeedLease) error {
	rows, err := tx.Query(ctx, `SELECT s.subscription_id,s.enabled_at,s.state='priming',s.source_id IS NULL,
		coalesce(src.host,''),coalesce(src.path_prefix,'') FROM public.subscriptions s LEFT JOIN public.sources src USING(source_id)
		WHERE s.feed_id=$1 AND s.state IN ('active','priming') ORDER BY s.subscription_id`, f.ID)
	if err != nil {
		return err
	}
	var scope store.FeedScope
	var direct bool
	_, err = pgx.ForEachRow(rows, []any{&scope.ID, &scope.EnabledAt, &scope.Priming, &direct, &scope.Host, &scope.PathPrefix}, func() error {
		if direct {
			f.Direct, f.Priming, f.EnabledAt = true, scope.Priming, scope.EnabledAt
		} else {
			f.Scopes = append(f.Scopes, scope)
		}
		return nil
	})
	return err
}

func checkParticipants(ctx context.Context, tx pgx.Tx, f store.FeedLease) error {
	current := store.FeedLease{ID: f.ID}
	if err := loadParticipants(ctx, tx, &current); err != nil {
		return err
	}
	if f.Direct != current.Direct || f.Priming != current.Priming || f.EnabledAt != current.EnabledAt || !slices.Equal(f.Scopes, current.Scopes) {
		return store.ErrLease
	}
	return nil
}

// Нулевая ревизия — опрос по расписанию. Ручная проверка обходит только обычный срок.
func (l *Library) ClaimFeed(ctx context.Context, id, revision int64, clock func() time.Time, ttl time.Duration, maxAttempts int) (store.FeedLease, error) {
	if clock == nil || ttl.Milliseconds() <= 0 || maxAttempts < 1 || maxAttempts > 8 {
		return store.FeedLease{}, store.ErrInvalid
	}
	f := store.FeedLease{ID: id}
	err := l.write(ctx, func(tx pgx.Tx) error {
		var last int64
		err := tx.QueryRow(ctx, `SELECT revision,url,host,url_digest,interval_minutes*60000,
			attempts,coalesce(etag,''),coalesce(last_modified,''),coalesce(last_attempt_at,0),
			greatest(lease_until,coalesce(retry_at,CASE WHEN $2::bigint=0 THEN next_poll_at ELSE 0 END))
			FROM public.feeds WHERE feed_id=$1 AND ($2=0 OR revision=$2)
			AND url IS NOT NULL AND blocked_reason IS NULL`, id, revision).Scan(
			&f.Revision, &f.URL, &f.Host, &f.URLDigest, &f.Interval,
			&f.Attempts, &f.ETag, &f.Modified, &last, &f.Until)
		if errors.Is(err, pgx.ErrNoRows) {
			return store.ErrConflict
		}
		if err != nil {
			return err
		}
		if err := loadParticipants(ctx, tx, &f); err != nil {
			return err
		}
		if !f.Direct && len(f.Scopes) == 0 {
			return store.ErrConflict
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
		if f.NeedsFullIssue() {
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
	AND EXISTS (SELECT FROM public.subscriptions WHERE feed_id=$1 AND state IN ('priming','active')) AND blocked_reason IS NULL`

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
