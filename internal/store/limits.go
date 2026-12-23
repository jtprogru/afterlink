package store

import (
	"context"
	"database/sql"
)

// ReserveHTTPTx returns the latest active deadline or reserves every group and returns zero.
func ReserveHTTPTx(ctx context.Context, tx *sql.Tx, keys []string, now, until int64) (int64, error) {
	if len(keys) == 0 || until <= now {
		return 0, ErrInvalid
	}
	var blocked int64
	for _, key := range keys {
		var deadline int64
		if err := tx.QueryRowContext(ctx, `SELECT coalesce(max(until),0) FROM http_limits WHERE key=?`, key).Scan(&deadline); err != nil {
			return 0, err
		}
		blocked = max(blocked, deadline)
	}
	if blocked > now {
		return blocked, nil
	}
	return 0, writeHTTPLimits(ctx, tx, keys, until, "spacing")
}

// ExtendHTTPTx records a received 429 independently of the caller's lease.
func ExtendHTTPTx(ctx context.Context, tx *sql.Tx, keys []string, until int64) error {
	return writeHTTPLimits(ctx, tx, keys, until, "rate_limit")
}

func writeHTTPLimits(ctx context.Context, tx *sql.Tx, keys []string, until int64, reason string) error {
	for _, key := range keys {
		var saved int64
		if err := tx.QueryRowContext(ctx, `INSERT INTO http_limits(key,until,reason) VALUES (?,?,?)
   ON CONFLICT(key) DO UPDATE SET until=max(until,excluded.until),
   reason=CASE WHEN until>excluded.until THEN reason ELSE excluded.reason END
   RETURNING until`, key, until, reason).Scan(&saved); err != nil {
			return err
		}
	}
	return nil
}
