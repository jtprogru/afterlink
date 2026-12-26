package postgres

import (
	"context"
	"crypto/rand"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

type indexEvent struct {
	id       int64
	article  source.ArticleID
	revision int64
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
			FROM due WHERE o.event_id=due.event_id RETURNING o.event_id,o.article_id,o.revision`,
			cutoff, e.token, l.outboxNow).Scan(&e.id, &e.article, &e.revision)
	})
	return e, err
}

// Acknowledge only our event, even if a newer revision was indexed. A failed
// attempt backs off for 1, 2, 4, ... seconds, capped at five minutes.
func (l *Library) finishIndex(ctx context.Context, tx pgx.Tx, e indexEvent, ack bool) error {
	tag, err := tx.Exec(ctx, `UPDATE public.outbox SET token=NULL,lease_until=NULL,
		delivered_at=CASE WHEN $4 THEN coalesce($3::timestamptz,clock_timestamp()) END,
		next_at=CASE WHEN $4 THEN next_at ELSE coalesce($3,clock_timestamp())
			+least(300,1 << least(attempts-1,9))*interval '1 second' END
		WHERE event_id=$1 AND token=$2 AND lease_until>coalesce($3,clock_timestamp()) AND delivered_at IS NULL`,
		e.id, e.token, l.outboxNow, ack)
	if err == nil && tag.RowsAffected() != 1 {
		return store.ErrLease
	}
	return err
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
	if err == nil || errors.Is(err, store.ErrLease) {
		return true, err
	}
	retryErr := l.write(ctx, func(tx pgx.Tx) error { return l.finishIndex(ctx, tx, e, false) })
	if retryErr != nil {
		return errors.Is(retryErr, store.ErrLease), errors.Join(err, retryErr)
	}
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
