package store

import (
	"context"
	"database/sql"
	"math"
	"slices"
	"time"
	_ "time/tzdata"
)

type Schedule struct {
	ID, Period, Cap, Boundary, Cursor, NextAt int64
	Zone                                      string
}

func (p Schedule) Validate() error {
	if p.Period < 1 || p.Period > 525600 || p.Cap < 1 || !slices.Contains(ScheduleZones(), p.Zone) {
		return ErrInvalid
	}
	return nil
}

func (p Schedule) LocalTime() (string, error) {
	if err := p.Validate(); err != nil {
		return "", err
	}
	loc, err := time.LoadLocation(p.Zone)
	if err != nil {
		return "", err
	}
	return time.UnixMilli(p.NextAt).In(loc).Format("02.01.2006 15:04:05 -0700"), nil
}

func (p *Schedule) Plan(now int64) error {
	if err := p.Validate(); err != nil {
		return err
	}
	interval := p.Period * 60000
	if now > math.MaxInt64-interval {
		return ErrInvalid
	}
	p.NextAt = now + interval
	_, err := p.LocalTime()
	return err
}

func activeSchedule(ctx context.Context, q Queryer) (*Schedule, error) {
	var p Schedule
	err := q.QueryRowContext(ctx, `SELECT id,period,zone,cap,boundary,cursor,next_at FROM schedules WHERE enabled=1`).Scan(&p.ID, &p.Period, &p.Zone, &p.Cap, &p.Boundary, &p.Cursor, &p.NextAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &p, p.Validate()
}

func (s *Store) EnableSchedule(ctx context.Context, p Schedule, now int64) error {
	if err := p.Plan(now); err != nil {
		return err
	}
	return s.Write(ctx, func(tx *sql.Tx) error {
		var id int64
		err := tx.QueryRowContext(ctx, `INSERT INTO schedules(period,zone,cap,boundary,cursor,next_at,enabled)
 SELECT ?,?,?,coalesce(max(seq),0),coalesce(max(seq),0),?,1 FROM articles WHERE true
 ON CONFLICT(enabled) WHERE enabled=1 DO NOTHING RETURNING id`, p.Period, p.Zone, p.Cap, p.NextAt).Scan(&id)
		if err == sql.ErrNoRows {
			return ErrConflict
		}
		return err
	})
}

func (s *Store) DisableSchedule(ctx context.Context, id int64) error {
	return s.Write(ctx, func(tx *sql.Tx) error {
		err := tx.QueryRowContext(ctx, `UPDATE schedules SET enabled=0 WHERE id=? AND enabled=1 RETURNING id`, id).Scan(&id)
		if err == sql.ErrNoRows {
			return ErrConflict
		}
		return err
	})
}

// Tick consumes at most the latest elapsed slot. It never runs jobs or signals a worker.
func (s *Store) Tick(ctx context.Context, now int64) (string, error) {
	var reason string
	err := s.Write(ctx, func(tx *sql.Tx) error {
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
			return ErrInvalid
		}
		var overlap bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM batches WHERE kind!='single' AND state IN ('active','paused'))`).Scan(&overlap); err != nil {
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
		if _, err := tx.ExecContext(ctx, `INSERT INTO timer_runs(schedule_id,scheduled_at,run_at,reason,batch_id,first_seq,last_seq)
 VALUES(?,?,?,?,nullif(?,0),nullif(?,0),nullif(?,0))`, p.ID, due, now, reason, id, first, last); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE schedules SET cursor=?,next_at=? WHERE id=?`, p.Cursor, due+interval, p.ID)
		return err
	})
	if err != nil {
		return "", err
	}
	return reason, nil
}
