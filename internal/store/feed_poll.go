package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"time"
)

type FeedScope struct {
	ID, EnabledAt    int64
	Host, PathPrefix string
	Priming          bool
}

type FeedLease struct {
	FinalAttempt                  bool
	Direct, Priming               bool // Участие и ожидание границы прямой подписки, независимо от Scopes.
	Host, URLDigest               string
	EnabledAt                     int64
	ID, Revision, Interval, Until int64
	Attempts                      int
	Token, URL, ETag, Modified    string
	Scopes                        []FeedScope
}

// NeedsFullIssue запрещает условный запрос, пока хотя бы одна подписка ждёт границы.
func (f FeedLease) NeedsFullIssue() bool {
	if f.Priming {
		return true
	}
	for _, scope := range f.Scopes {
		if scope.Priming {
			return true
		}
	}
	return false
}

const dueFeedsSQL = `SELECT feed_id FROM feeds f
 WHERE blocked_reason IS NULL AND (lease_until IS NULL OR lease_until<=?) AND coalesce(retry_at,next_poll_at)<=?
 AND EXISTS(SELECT 1 FROM subscriptions u WHERE u.feed_id=f.feed_id AND state IN ('priming','active'))
 ORDER BY coalesce(retry_at,next_poll_at),feed_id`

func (s *Store) DueFeeds(ctx context.Context, now int64) ([]int64, error) {
	rows, err := s.DB.QueryContext(ctx, dueFeedsSQL, now, now)
	if err != nil {
		return nil, err
	}
	defer closeRows(rows)
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// ClaimFeed uses revision zero for a scheduled check. A manual check may advance only the ordinary interval.
func (s *Store) ClaimFeed(ctx context.Context, id, revision int64, clock func() time.Time, ttl time.Duration, maxAttempts int) (FeedLease, error) {
	f := FeedLease{ID: id}
	err := s.Write(ctx, func(tx *sql.Tx) error {
		now := clock().UnixMilli()
		var lease, retry, next, last int64
		var blocked bool
		err := tx.QueryRowContext(ctx, `SELECT url,revision,interval_minutes*60000,attempts,coalesce(etag,''),coalesce(last_modified,''),
   coalesce(lease_until,0),coalesce(retry_at,0),next_poll_at,blocked_reason IS NOT NULL,coalesce(last_attempt_at,0) FROM feeds WHERE feed_id=?`, id).Scan(&f.URL, &f.Revision, &f.Interval, &f.Attempts, &f.ETag, &f.Modified, &lease, &retry, &next, &blocked, &last)
		if err != nil {
			return err
		}
		if blocked || revision != 0 && revision != f.Revision {
			return ErrConflict
		}
		rows, err := tx.QueryContext(ctx, `SELECT subscription_id,enabled_at,host,path_prefix,state='priming' FROM subscriptions JOIN source_scopes USING(source_id) WHERE feed_id=? AND state IN ('priming','active') ORDER BY subscription_id`, id)
		if err != nil {
			return err
		}
		defer closeRows(rows)
		for rows.Next() {
			var scope FeedScope
			if err := rows.Scan(&scope.ID, &scope.EnabledAt, &scope.Host, &scope.PathPrefix, &scope.Priming); err != nil {
				return err
			}
			f.Scopes = append(f.Scopes, scope)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if len(f.Scopes) == 0 {
			return ErrConflict
		}
		due := retry
		if due == 0 && revision == 0 {
			due = next
		}
		f.Until = max(lease, due)
		if f.Until > now {
			return nil
		}
		// A crash after authorisation, or a lower attempt limit after restart, cannot grant an extra GET.
		if f.Attempts >= maxAttempts {
			f.Attempts = 0
			f.Until = max(retry, last+f.Interval)
			if _, err := tx.ExecContext(ctx, `UPDATE feeds SET attempts=0,retry_at=? WHERE feed_id=?`, f.Until, id); err != nil {
				return err
			}
			if f.Until > now {
				return nil
			}
		}
		f.FinalAttempt = f.Attempts+1 >= maxAttempts
		f.Token = rand.Text()
		f.Until = now + ttl.Milliseconds()
		return sourceChanged(tx.ExecContext(ctx, `UPDATE feeds SET lease_token=?,lease_until=? WHERE feed_id=? AND revision=? AND (lease_until IS NULL OR lease_until<=?)`, f.Token, f.Until, id, f.Revision, now))
	})
	return f, err
}

func (f FeedLease) update(ctx context.Context, tx *sql.Tx, now int64, fields string, args ...any) error {
	args = append(args, f.ID, f.Token, f.Revision, now)
	err := sourceChanged(tx.ExecContext(ctx, `UPDATE feeds SET `+fields+` WHERE feed_id=? AND lease_token=? AND revision=? AND lease_until>?`, args...))
	if errors.Is(err, ErrConflict) {
		return ErrLease
	}
	return err
}

func (f FeedLease) Authorize(ctx context.Context, tx *sql.Tx, now int64) error {
	// Persist the cycle floor before sending: cancellation may leave no response to commit.
	retry := f.Until
	if f.FinalAttempt {
		retry = max(retry, now+f.Interval)
	}
	return f.update(ctx, tx, now, `attempts=attempts+1,last_attempt_at=?,retry_at=?`, now, retry)
}

func (s *Store) ReleaseFeed(ctx context.Context, f FeedLease) error {
	return s.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE feeds SET lease_token=NULL,lease_until=NULL WHERE feed_id=? AND lease_token=?`, f.ID, f.Token)
		return err
	})
}

func (s *Store) FailFeed(ctx context.Context, f FeedLease, clock func() time.Time, reason string, blocked bool, retry int64, attempts int) (int64, error) {
	var due int64
	err := s.Write(ctx, func(tx *sql.Tx) error {
		now := clock().UnixMilli()
		next := now + f.Interval
		due = next
		if retry != 0 {
			if attempts == 0 {
				retry = max(next, retry)
			}
			due = retry
		}
		return f.update(ctx, tx, now, `lease_token=NULL,lease_until=NULL,error_count=error_count+1,error_code=?,blocked_reason=CASE WHEN ? THEN ? END,summary='',next_poll_at=?,retry_at=nullif(?,0),attempts=?,revision=revision+?`, reason, blocked, reason, next, retry, attempts, blocked)
	})
	return due, err
}
