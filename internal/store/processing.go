package store

import (
	"context"
	"math"
	"slices"
)

type Processing struct {
	Preview              BatchPreview
	EstimateSeconds      int64
	History              []Batch
	Counts               map[string]int
	Running              []BatchArticle
	Heartbeat, NextRetry *int64
	Recent               bool
	Limits               []ProcessingLimit
	RateLimited          []string
	Schedule             *Schedule
	Runs                 []TimerRun
}

type Batch struct {
	ID, CreatedAt                int64
	Kind, State                  string
	Jobs                         []BatchJob
	Succeeded, Failed, Cancelled int
}

func (b Batch) Finished() int { return b.Succeeded + b.Failed + b.Cancelled }

type BatchJob struct {
	BatchArticle
	ID, UpdatedAt, NextAt, Attempts         int64
	State, Stage, Operation, Error, Warning string
}

type ProcessingLimit struct {
	Key, Reason      string
	Until, Remaining int64
}

type TimerRun struct {
	ScheduledAt, RunAt, FirstSeq, LastSeq int64
	Reason                                string
	Batch                                 *Batch
}

// Processing reads all live regions in one SQLite snapshot, using the same clock for every deadline.
func (s *Store) Processing(ctx context.Context, limit, now int64) (Processing, error) {
	var p Processing
	if limit < 0 {
		return p, ErrInvalid
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return p, err
	}
	defer func() { _ = tx.Rollback() }()
	p.Preview, err = batchPreview(ctx, tx, 0, limit)
	if err != nil {
		return p, err
	}
	if err = p.history(ctx, tx); err != nil {
		return p, err
	}
	if err = p.activity(ctx, tx, now); err != nil {
		return p, err
	}
	p.Schedule, err = activeSchedule(ctx, tx)
	if err != nil {
		return p, err
	}
	if err = p.timerRuns(ctx, tx); err != nil {
		return p, err
	}
	return p, tx.Commit()
}

func (p *Processing) history(ctx context.Context, q Queryer) error {
	rows, err := q.QueryContext(ctx, `SELECT b.id,b.kind,b.state,b.created_at,j.id,j.state,j.stage,j.operation,j.attempts,j.updated_at,j.next_at,
 coalesce(j.error,''),coalesce(j.warning,''),a.id,a.seq,a.title
 FROM batches b JOIN jobs j ON j.batch_id=b.id JOIN articles a ON a.id=j.article_id ORDER BY b.id DESC,j.id`)
	if err != nil {
		return err
	}
	defer closeRows(rows)
	p.Counts = make(map[string]int)
	var current *Batch
	for rows.Next() {
		var b Batch
		var j BatchJob
		if err := rows.Scan(&b.ID, &b.Kind, &b.State, &b.CreatedAt, &j.ID, &j.State, &j.Stage, &j.Operation, &j.Attempts, &j.UpdatedAt, &j.NextAt, &j.Error, &j.Warning, &j.ArticleID, &j.Seq, &j.Title); err != nil {
			return err
		}
		if current == nil || current.ID != b.ID {
			p.History = append(p.History, b)
			current = &p.History[len(p.History)-1]
		}
		current.Jobs = append(current.Jobs, j)
		p.Counts[j.State]++
		switch j.State {
		case "running":
			p.Running = append(p.Running, j.BatchArticle)
		case "retry_wait":
			if b.State == "active" && (p.NextRetry == nil || *p.NextRetry > j.NextAt) {
				p.NextRetry = &j.NextAt
			}
		case "succeeded":
			current.Succeeded++
		case "failed":
			current.Failed++
		case "cancelled":
			current.Cancelled++
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	var total float64
	var samples int
	for _, b := range p.History {
		if b.State != "done" || b.Kind == "single" {
			continue
		}
		end := b.CreatedAt
		for _, job := range b.Jobs {
			end = max(end, job.UpdatedAt)
		}
		if end > b.CreatedAt {
			total += float64(end-b.CreatedAt) / float64(len(b.Jobs))
			samples++
		}
	}
	if samples > 0 {
		p.EstimateSeconds = int64(math.Ceil(total / float64(samples) * float64(p.Preview.Count) / 1000))
	}
	return nil
}

func (p *Processing) activity(ctx context.Context, q Queryer, now int64) error {
	if err := q.QueryRowContext(ctx, `SELECT (SELECT heartbeat_at FROM worker_status WHERE id=1)`).Scan(&p.Heartbeat); err != nil {
		return err
	}
	p.Recent = p.Heartbeat != nil && *p.Heartbeat > now-30000
	pending := p.Counts["queued"] + p.Counts["running"] + p.Counts["retry_wait"]
	rows, err := q.QueryContext(ctx, `SELECT key,reason,until FROM http_limits WHERE until>? AND (reason='rate_limit' OR ?>0) ORDER BY until,key`, now, pending)
	if err != nil {
		return err
	}
	defer closeRows(rows)
	for rows.Next() {
		var l ProcessingLimit
		if err := rows.Scan(&l.Key, &l.Reason, &l.Until); err != nil {
			return err
		}
		l.Remaining = int64((uint64(l.Until)-uint64(now)-1)/1000) + 1
		p.Limits = append(p.Limits, l)
		if l.Reason == "rate_limit" {
			p.RateLimited = append(p.RateLimited, l.Key)
		}
	}
	slices.Sort(p.RateLimited)
	return rows.Err()
}

func (p *Processing) timerRuns(ctx context.Context, q Queryer) error {
	rows, err := q.QueryContext(ctx, `SELECT scheduled_at,run_at,reason,coalesce(batch_id,0),coalesce(first_seq,0),coalesce(last_seq,0)
 FROM timer_runs ORDER BY run_at DESC,schedule_id DESC,scheduled_at DESC`)
	if err != nil {
		return err
	}
	defer closeRows(rows)
	timers := make(map[int64]*Batch)
	for i := range p.History {
		b := &p.History[i]
		if b.Kind == "timer" {
			timers[b.ID] = b
		}
	}
	for rows.Next() {
		var r TimerRun
		var id int64
		if err := rows.Scan(&r.ScheduledAt, &r.RunAt, &r.Reason, &id, &r.FirstSeq, &r.LastSeq); err != nil {
			return err
		}
		r.Batch = timers[id]
		p.Runs = append(p.Runs, r)
	}
	return rows.Err()
}
