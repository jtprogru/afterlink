package postgres

import (
	"context"
	"crypto/rand"
	"errors"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jtprogru/afterlink/internal/logging"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

type indexEvent struct {
	id       int64
	article  source.ArticleID
	revision int64
	snapshot int64
	attempts int
	token    string
}

func (l *Library) claimIndex(ctx context.Context, cutoff *time.Time) (indexEvent, error) {
	e := indexEvent{token: rand.Text()}
	err := l.write(ctx, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `WITH due AS (
			SELECT event_id FROM public.outbox WHERE delivered_at IS NULL
			AND next_at<=coalesce($1::timestamptz,statement_timestamp())
			AND (lease_until IS NULL OR lease_until<=coalesce($1,statement_timestamp()))
			ORDER BY next_at,event_id LIMIT 1 FOR UPDATE SKIP LOCKED)
			UPDATE public.outbox o SET token=$2,attempts=attempts+1,
			lease_until=coalesce($3::timestamptz,clock_timestamp())+interval '5 minutes'
			FROM due WHERE o.event_id=due.event_id RETURNING o.event_id,o.article_id,o.revision,o.snapshot_id,o.attempts`,
			cutoff, e.token, l.outboxNow).Scan(&e.id, &e.article, &e.revision, &e.snapshot, &e.attempts)
	})
	return e, err
}

// Acknowledge only our event, even if a newer revision was indexed. A failed
// attempt backs off for 1, 2, 4, ... seconds, capped at five minutes.
func (l *Library) finishIndex(ctx context.Context, tx pgx.Tx, e indexEvent, ack bool) (time.Time, error) {
	// Acknowledgement preserves the initial -infinity; only retries have a finite deadline.
	var next pgtype.Timestamptz
	err := tx.QueryRow(ctx, `UPDATE public.outbox SET token=NULL,lease_until=NULL,
		delivered_at=CASE WHEN $4 THEN coalesce($3::timestamptz,clock_timestamp()) END,
		next_at=CASE WHEN $4 THEN next_at ELSE coalesce($3,clock_timestamp())
			+least(300,1 << least(attempts-1,9))*interval '1 second' END
		WHERE event_id=$1 AND token=$2 AND lease_until>coalesce($3,clock_timestamp()) AND delivered_at IS NULL
		RETURNING next_at`, e.id, e.token, l.outboxNow, ack).Scan(&next)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, store.ErrLease
	}
	return next.Time, err
}

func indexReason(err error) string {
	switch {
	case errors.Is(err, store.ErrLease):
		return "lease_lost"
	case errors.Is(err, store.ErrBinding):
		return "binding"
	case errors.Is(err, store.ErrConflict):
		return "changed"
	case errors.Is(err, store.ErrInvalid):
		return "invalid"
	case errors.Is(err, context.Canceled):
		return "cancelled"
	}
	if _, ok := errors.AsType[indexReadError](err); ok || errors.Is(err, store.ErrBucket) {
		return "bucket"
	}
	if _, ok := errors.AsType[*pgconn.PgError](err); ok || errors.Is(err, store.ErrDatabase) {
		return "database"
	}
	return "unknown"
}

func (e indexEvent) logger(ctx context.Context) *slog.Logger {
	return logging.From(ctx).With("component", "indexer", "outbox_id", e.id, "event_snapshot_id", e.snapshot, "attempts_used", e.attempts)
}

func (e indexEvent) failed(ctx context.Context, stage string, err error) {
	level, msg := slog.LevelError, "Не удалось записать отсрочку индексации"
	if errors.Is(err, store.ErrLease) {
		level, msg = slog.LevelWarn, "Захват события индекса утрачен"
	}
	e.logger(ctx).Log(ctx, level, msg, "event", "index.failed", "stage", stage, "reason", indexReason(err))
}

type indexRetryWindow struct {
	at         time.Time
	suppressed int
}

func (l *Library) logIndexRetry(ctx context.Context, e indexEvent, err error, next time.Time) {
	if !logging.From(ctx).Enabled(ctx, slog.LevelWarn) {
		return
	}
	// Индексатор работает последовательно на выделенной сессии. Ключи — только коды indexReason.
	if l.indexRetries == nil {
		l.indexRetries = make(map[string]indexRetryWindow)
	}
	reason, now := indexReason(err), time.Now()
	last := l.indexRetries[reason]
	if now.Sub(last.at) < time.Minute {
		last.suppressed++
		l.indexRetries[reason] = last
		return
	}
	l.indexRetries[reason] = indexRetryWindow{at: now}
	e.logger(ctx).Warn("Индексация отложена", "event", "index.retry", "reason", reason, "next_at", next.UTC(), "suppressed", last.suppressed)
}

// The internal bool means we can move on to another event, including after a retry.
func (l *Library) indexNext(ctx context.Context, cutoff *time.Time, retryChanged bool) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	e, err := l.claimIndex(ctx, cutoff)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	err = l.applyIndex(ctx, e, true)
	if retryChanged && errors.Is(err, errRevisionChanged) && ctx.Err() == nil {
		// Одно повторное чтение с тем же токеном; новая ревизия имеет своё событие.
		err = l.applyIndex(ctx, e, true)
	}
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	if err == nil {
		return true, nil
	}
	if errors.Is(err, store.ErrLease) {
		e.failed(ctx, "apply", err)
		return true, err
	}
	var next time.Time
	retryErr := l.write(ctx, func(tx pgx.Tx) error {
		var saveErr error
		next, saveErr = l.finishIndex(ctx, tx, e, false)
		return saveErr
	})
	if retryErr != nil {
		e.failed(ctx, "retry", retryErr)
		return errors.Is(retryErr, store.ErrLease), errors.Join(err, retryErr)
	}
	l.logIndexRetry(ctx, e, err, next)
	return true, err
}

// IndexNext reports true only for a committed delivery.
func (l *Library) IndexNext(ctx context.Context) (bool, error) {
	attempted, err := l.indexNext(ctx, l.outboxNow, false)
	return attempted && err == nil, err
}

// UpdateIndex drains events due at the start, reporting the first document failure after the rest.
func (l *Library) UpdateIndex(ctx context.Context) (int, error) {
	var first error
	n := 0
	var cutoff time.Time
	if err := l.conn.QueryRow(ctx, `SELECT coalesce($1::timestamptz,clock_timestamp())`, l.outboxNow).Scan(&cutoff); err != nil {
		return 0, err
	}
	for {
		attempted, err := l.indexNext(ctx, &cutoff, true)
		if !attempted {
			if err != nil {
				return n, errors.Join(first, err)
			}
			break
		}
		if err == nil {
			n++
		} else if first == nil {
			first = err
		}
	}
	return n, first
}

// QueueMissingIndex schedules absent or lagging projections after restoration.
// A live claim or delayed retry keeps its owner and deadline.
func (l *Library) QueueMissingIndex(ctx context.Context) (int64, error) {
	var n int64
	err := l.write(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `INSERT INTO public.outbox AS event(article_id,revision,snapshot_id)
			SELECT a.id,a.revision,a.current_snapshot_id`+indexCoverage+`
			WHERE idx.article_id IS NULL
			ON CONFLICT(article_id,revision) DO UPDATE
			SET delivered_at=NULL,next_at=clock_timestamp(),attempts=0 WHERE event.delivered_at IS NOT NULL`)
		n = tag.RowsAffected()
		return err
	})
	if err != nil {
		return 0, err
	}
	return n, nil
}

// RunIndexer uses a dedicated Library. Only an empty queue needs a polling delay.
func (l *Library) RunIndexer(ctx context.Context) error {
	for {
		attempted, err := l.indexNext(ctx, l.outboxNow, false)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if attempted {
			continue
		}
		if err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
}
