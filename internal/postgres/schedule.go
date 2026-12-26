package postgres

import (
	"context"
	"errors"
	"math"

	"github.com/jackc/pgx/v5"
	"github.com/jtprogru/afterlink/internal/store"
)

func activeSchedule(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}) (*store.Schedule, error) {
	var p store.Schedule
	err := q.QueryRow(ctx, `SELECT id,period,zone,cap,boundary,cursor,next_at FROM public.schedules WHERE enabled`).Scan(
		&p.ID, &p.Period, &p.Zone, &p.Cap, &p.Boundary, &p.Cursor, &p.NextAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &p, p.Validate()
}

func (l *Library) ActiveSchedule(ctx context.Context) (*store.Schedule, error) {
	if err := l.checkBinding(ctx); err != nil {
		return nil, err
	}
	return activeSchedule(ctx, l.conn)
}

func (l *Library) EnableSchedule(ctx context.Context, p store.Schedule, now int64) error {
	if err := p.Plan(now); err != nil {
		return err
	}
	return l.write(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `INSERT INTO public.schedules(period,zone,cap,boundary,cursor,next_at,enabled)
			SELECT $1,$2,$3,`+l.boundarySQL()+`,`+l.boundarySQL()+`,$4,true FROM public.articles
			ON CONFLICT (enabled) WHERE enabled DO NOTHING`, p.Period, p.Zone, p.Cap, p.NextAt)
		if err == nil && tag.RowsAffected() != 1 {
			return store.ErrConflict
		}
		return err
	})
}

func (l *Library) DisableSchedule(ctx context.Context, id int64) error {
	return l.write(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE public.schedules SET enabled=false WHERE id=$1 AND enabled`, id)
		if err == nil && tag.RowsAffected() != 1 {
			return store.ErrConflict
		}
		return err
	})
}

// Tick учитывает только последний наступивший срок, не запуская обработчик.
func (l *Library) Tick(ctx context.Context, now int64) (string, error) {
	var reason string
	err := l.write(ctx, func(tx pgx.Tx) error {
		p, err := activeSchedule(ctx, tx)
		if err != nil {
			return err
		}
		if p == nil {
			reason = "disabled"
			return nil
		}
		if now < p.NextAt {
			reason = "early"
			return nil
		}
		interval := p.Period * 60000
		due := now - int64((uint64(now)-uint64(p.NextAt))%uint64(interval))
		if due > math.MaxInt64-interval {
			return store.ErrInvalid
		}
		var overlap bool
		err = tx.QueryRow(ctx, `SELECT EXISTS (SELECT FROM public.batches b JOIN public.jobs j ON j.batch_id=b.id
			WHERE b.kind<>'single' AND b.state IN ('active','paused') AND j.finished_at IS NULL)`).Scan(&overlap)
		if err != nil {
			return err
		}
		var id, first, last int64
		reason = "overlap"
		if !overlap {
			preview, err := batchPreview(ctx, tx, p.Cursor, p.Cap)
			if err != nil {
				return err
			}
			p.Cursor = preview.Cursor
			reason = "empty"
			if len(preview.Waiting) > 0 {
				id, err = createBatch(ctx, tx, "timer", preview.Waiting, now)
				if err != nil {
					return err
				}
				first = preview.Waiting[0].Seq
				last = preview.Waiting[len(preview.Waiting)-1].Seq
				reason = "scheduled"
				if due > p.NextAt {
					reason = "catchup"
				}
			}
		}
		_, err = tx.Exec(ctx, `INSERT INTO public.timer_runs(schedule_id,scheduled_at,run_at,reason,batch_id,first_seq,last_seq)
			VALUES ($1,$2,$3,$4,nullif($5::bigint,0),nullif($6::bigint,0),nullif($7::bigint,0))`, p.ID, due, now, reason, id, first, last)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE public.schedules SET cursor=$1,next_at=$2 WHERE id=$3`, p.Cursor, due+interval, p.ID)
		return err
	})
	if err != nil {
		return "", err
	}
	return reason, nil
}
