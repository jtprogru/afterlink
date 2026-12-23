package store

import (
	"context"
	"database/sql"
)

type SourceInput struct {
	Name, HomeURL, Host, PathPrefix, Question, FeedURL string
	IntervalMinutes                                    int
}

func sourceChanged(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err == nil && n != 1 {
		return ErrConflict
	}
	return err
}

// RegisterSource writes a validated rule and, optionally, a paused subscription together.
func (s *Store) RegisterSource(ctx context.Context, in SourceInput) (int64, error) {
	var id int64
	err := s.Write(ctx, func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(ctx, `INSERT INTO sources(name,home_url,question) VALUES(?,?,?) RETURNING source_id`, in.Name, in.HomeURL, in.Question).Scan(&id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO source_scopes VALUES(?,?,?)`, id, in.Host, in.PathPrefix); err != nil {
			return err
		}
		if in.FeedURL != "" {
			return attachFeed(ctx, tx, id, in.FeedURL, in.IntervalMinutes)
		}
		return nil
	})
	return id, err
}

func attachFeed(ctx context.Context, tx *sql.Tx, id int64, raw string, interval int) error {
	var feedID int64
	// A shared physical feed keeps its existing interval until explicitly edited.
	err := tx.QueryRowContext(ctx, `INSERT INTO feeds(url,interval_minutes) VALUES(?,?) ON CONFLICT(url) DO UPDATE SET revision=revision+1 RETURNING feed_id`, raw, interval).Scan(&feedID)
	if err != nil {
		return err
	}
	return sourceChanged(tx.ExecContext(ctx, `INSERT INTO subscriptions(source_id,feed_id) VALUES(?,?) ON CONFLICT(source_id,feed_id) DO UPDATE SET state='paused' WHERE state='retired'`, id, feedID))
}

func (s *Store) AttachFeed(ctx context.Context, id, revision int64, raw string, interval int) error {
	return s.Write(ctx, func(tx *sql.Tx) error {
		if err := sourceChanged(tx.ExecContext(ctx, `UPDATE sources SET revision=revision+1 WHERE source_id=? AND revision=?`, id, revision)); err != nil {
			return err
		}
		return attachFeed(ctx, tx, id, raw, interval)
	})
}

func (s *Store) UpdateSource(ctx context.Context, id, revision int64, in SourceInput, now int64) error {
	return s.Write(ctx, func(tx *sql.Tx) error {
		if err := sourceChanged(tx.ExecContext(ctx, `UPDATE sources SET name=?,home_url=?,question=?,revision=revision+1 WHERE source_id=? AND revision=?`, in.Name, in.HomeURL, in.Question, id, revision)); err != nil {
			return err
		}
		var same bool
		if err := tx.QueryRowContext(ctx, `SELECT host=? AND path_prefix=? FROM source_scopes WHERE source_id=?`, in.Host, in.PathPrefix, id).Scan(&same); err != nil || same {
			return err
		}
		if err := sourceChanged(tx.ExecContext(ctx, `UPDATE source_scopes SET host=?,path_prefix=? WHERE source_id=?`, in.Host, in.PathPrefix, id)); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE subscriptions SET state='priming',enabled_at=?,baseline_at=NULL WHERE source_id=? AND state IN ('priming','active')`, now, id); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE feeds SET revision=revision+1,next_poll_at=CASE WHEN feed_id IN (SELECT feed_id FROM subscriptions WHERE source_id=? AND state='priming') THEN ? ELSE next_poll_at END WHERE feed_id IN (SELECT feed_id FROM subscriptions WHERE source_id=?)`, id, now, id)
		return err
	})
}

func (s *Store) ChangeSubscription(ctx context.Context, id, revision int64, action string, now int64) error {
	return s.Write(ctx, func(tx *sql.Tx) error {
		var state string
		var feedID int64
		if err := tx.QueryRowContext(ctx, `SELECT state,feed_id FROM subscriptions WHERE subscription_id=?`, id).Scan(&state, &feedID); err != nil {
			return err
		}
		var next string
		switch {
		case action == "enable" && state == "paused":
			next = "priming"
		case action == "pause" && (state == "priming" || state == "active"):
			next = "paused"
		case action == "retire" && state != "retired":
			next = "retired"
		default:
			return ErrConflict
		}
		if err := sourceChanged(tx.ExecContext(ctx, `UPDATE subscriptions SET state=?,enabled_at=CASE WHEN ? THEN ? ELSE enabled_at END,baseline_at=CASE WHEN ? THEN NULL ELSE baseline_at END WHERE subscription_id=? AND EXISTS (SELECT 1 FROM source_scopes c WHERE c.source_id=subscriptions.source_id)`, next, next == "priming", now, next == "priming", id)); err != nil {
			return err
		}
		return sourceChanged(tx.ExecContext(ctx, `UPDATE feeds SET revision=revision+1,next_poll_at=CASE WHEN ? THEN ? ELSE next_poll_at END WHERE feed_id=? AND revision=?`, next == "priming", now, feedID, revision))
	})
}

func (s *Store) SetFeedInterval(ctx context.Context, id, revision int64, minutes int) error {
	if minutes < 5 || minutes > 1440 {
		return ErrInvalid
	}
	return s.Write(ctx, func(tx *sql.Tx) error {
		return sourceChanged(tx.ExecContext(ctx, `UPDATE feeds SET interval_minutes=?,revision=revision+1,
   next_poll_at=CASE WHEN last_success_at IS NOT NULL AND error_code IS NULL AND NOT EXISTS(SELECT 1 FROM subscriptions WHERE feed_id=? AND state='priming') THEN last_success_at+?*60000 ELSE next_poll_at END WHERE feed_id=? AND revision=?`, minutes, id, minutes, id, revision))
	})
}

func (s *Store) UnblockFeed(ctx context.Context, id, revision int64) error {
	return s.Write(ctx, func(tx *sql.Tx) error {
		return sourceChanged(tx.ExecContext(ctx, `UPDATE feeds SET blocked_reason=NULL,revision=revision+1 WHERE feed_id=? AND revision=? AND blocked_reason IS NOT NULL`, id, revision))
	})
}

type SourceRule struct {
	SourceInput
	ID, Revision  int64
	Subscriptions []Subscription
}

type Subscription struct {
	RateLimitedUntil                                                                  int64
	ID, FeedID, Revision, LastAttempt, LastSuccess, Next, Retry, ErrorCount, Baseline int64
	State, URL, Format, Error, Blocked, Summary, Shared                               string
	IntervalMinutes                                                                   int
}

func (s *Store) SourceRules(ctx context.Context) ([]SourceRule, error) {
	rows, err := s.DB.QueryContext(ctx, `WITH related AS (
  SELECT feed_id,group_concat(name||' (#'||subscription_id||')',', ' ORDER BY subscription_id) shared FROM subscriptions JOIN sources USING(source_id) WHERE state!='retired' GROUP BY feed_id)
  SELECT s.source_id,s.revision,s.name,s.home_url,s.question,c.host,c.path_prefix,
   coalesce(u.subscription_id,0),coalesce(u.state,''),coalesce(f.feed_id,0),coalesce(f.revision,0),coalesce(f.url,''),coalesce(f.interval_minutes,0),
   coalesce(f.format,''),coalesce(f.last_attempt_at,0),coalesce(f.last_success_at,0),coalesce(f.next_poll_at,0),coalesce(f.retry_at,0),
   coalesce(f.error_count,0),coalesce(f.error_code,''),coalesce(f.blocked_reason,''),coalesce(f.summary,''),coalesce(u.baseline_at,0),coalesce(r.shared,'')
   FROM sources s JOIN source_scopes c USING(source_id) LEFT JOIN subscriptions u USING(source_id) LEFT JOIN feeds f USING(feed_id) LEFT JOIN related r USING(feed_id)
   ORDER BY s.source_id DESC,u.subscription_id`)
	if err != nil {
		return nil, err
	}
	defer closeRows(rows)
	var rules []SourceRule
	for rows.Next() {
		var a SourceRule
		var f Subscription
		if err := rows.Scan(&a.ID, &a.Revision, &a.Name, &a.HomeURL, &a.Question, &a.Host, &a.PathPrefix, &f.ID, &f.State, &f.FeedID, &f.Revision, &f.URL, &f.IntervalMinutes, &f.Format, &f.LastAttempt, &f.LastSuccess, &f.Next, &f.Retry, &f.ErrorCount, &f.Error, &f.Blocked, &f.Summary, &f.Baseline, &f.Shared); err != nil {
			return nil, err
		}
		if len(rules) == 0 || rules[len(rules)-1].ID != a.ID {
			rules = append(rules, a)
		}
		if f.ID != 0 {
			last := &rules[len(rules)-1]
			last.Subscriptions = append(last.Subscriptions, f)
		}
	}
	return rules, rows.Err()
}

func (s *Store) FeedRateLimits(ctx context.Context, now int64) (map[string]int64, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT key,until FROM http_limits WHERE reason='rate_limit' AND until>?`, now)
	if err != nil {
		return nil, err
	}
	defer closeRows(rows)
	limits := make(map[string]int64)
	for rows.Next() {
		var key string
		var until int64
		if err := rows.Scan(&key, &until); err != nil {
			return nil, err
		}
		limits[key] = until
	}
	return limits, rows.Err()
}
