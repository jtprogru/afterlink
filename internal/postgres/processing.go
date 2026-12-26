package postgres

import (
	"context"
	"math"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jtprogru/afterlink/internal/httpclient"
	"github.com/jtprogru/afterlink/internal/store"
)

const jobState = `CASE WHEN finished_at IS NULL THEN ` + activeState + `
	WHEN cancelled THEN 'cancelled' WHEN failure IS NULL THEN 'succeeded' ELSE 'failed' END`

const jobOperation = `coalesce(legacy_operation, CASE WHEN rebuild THEN 'rebuild' WHEN images_only THEN 'images' WHEN html_origin='manual' THEN 'browser'
	WHEN expected_snapshot_id IS NULL OR checkpoint_id IS NOT NULL OR html_source IS NOT NULL THEN 'process' ELSE 'refresh' END)`

// Для перенесённого задания показываем состояние SQLite до первого перехода в новой очереди.
const jobDetails = `coalesce(j.legacy_stage,''),coalesce(j.legacy_error,''),
	coalesce(j.legacy_warning,CASE WHEN j.images_incomplete THEN 'Не все изображения скачаны.' ELSE '' END),
	coalesce(j.legacy_updated_at,floor(extract(epoch FROM coalesce(j.finished_at,j.created_at))*1000)::bigint),coalesce(j.failure,'')`

func (l *Library) Processing(ctx context.Context, limit, now int64) (store.Processing, error) {
	var p store.Processing
	if limit < 0 {
		return p, store.ErrInvalid
	}
	err := l.readSnapshot(ctx, func(tx pgx.Tx) error {
		var err error
		p.Preview, err = batchPreview(ctx, tx, 0, limit)
		if err != nil {
			return err
		}
		if err := processingHistory(ctx, tx, &p); err != nil {
			return err
		}
		if err := processingLimits(ctx, tx, &p, now); err != nil {
			return err
		}
		p.Schedule, err = activeSchedule(ctx, tx)
		if err != nil {
			return err
		}
		return processingRuns(ctx, tx, &p)
	})
	return p, err
}

func processingHistory(ctx context.Context, tx pgx.Tx, p *store.Processing) error {
	// Отрицательные номера одиночных запусков не пересекаются с управляемыми партиями.
	rows, err := tx.Query(ctx, `SELECT coalesce(b.id,-j.job_no),coalesce(b.kind,'single'),coalesce(b.state,'active'),
		coalesce(b.created_at,floor(extract(epoch FROM j.created_at)*1000)::bigint) AS started,
		j.job_no,`+jobState+`,`+jobOperation+`,j.attempts,j.next_at,j.created_at,j.finished_at,`+jobDetails+`,
		a.id,a.seq,coalesce(o.title,s.metadata->>'Title',a.initial_metadata->>'Title','')
		FROM public.jobs j LEFT JOIN public.batches b ON b.id=j.batch_id
		JOIN public.articles a ON a.id=j.article_id LEFT JOIN public.snapshots s ON s.id=a.current_snapshot_id
		LEFT JOIN public.metadata_overrides o ON o.snapshot_id=s.id AND o.article_id=a.id
		WHERE NOT j.superseded ORDER BY started DESC,b.id DESC,CASE WHEN b.id IS NULL THEN -j.job_no ELSE j.job_no END`)
	if err != nil {
		return err
	}
	defer rows.Close()
	p.Counts = make(map[string]int)
	var current *store.Batch
	var start, end time.Time
	var total float64
	var samples int
	finishBatch := func() {
		if current == nil || current.State == "stopped" || current.Finished() != len(current.Jobs) {
			return
		}
		current.State = "done"
		// Для длительности берём оба срока по часам БД, а не время запуска от клиента.
		if current.Kind != "single" && end.After(start) {
			total += end.Sub(start).Seconds() / float64(len(current.Jobs))
			samples++
		}
	}
	for rows.Next() {
		var b store.Batch
		var j store.BatchJob
		var created time.Time
		var finished *time.Time
		var failure string
		if err := rows.Scan(&b.ID, &b.Kind, &b.State, &b.CreatedAt, &j.ID, &j.State, &j.Operation, &j.Attempts, &j.NextAt,
			&created, &finished, &j.Stage, &j.Error, &j.Warning, &j.UpdatedAt, &failure, &j.ArticleID, &j.Seq, &j.Title); err != nil {
			return err
		}
		if current == nil || current.ID != b.ID {
			finishBatch()
			p.History = append(p.History, b)
			current = &p.History[len(p.History)-1]
			start, end = created, time.Time{}
		} else if created.Before(start) {
			start = created
		}
		if finished != nil && finished.After(end) {
			end = *finished
		}
		if j.Error == "" {
			j.Error = downloadFailure(failure)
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
	finishBatch()
	if samples > 0 {
		p.EstimateSeconds = int64(math.Ceil(total / float64(samples) * float64(p.Preview.Count)))
	}
	return nil
}

func safeLimitKey(key string) bool {
	u, err := httpclient.ValidateURL("https://" + key)
	return err == nil && u.Host == key
}

func processingLimits(ctx context.Context, tx pgx.Tx, p *store.Processing, now int64) error {
	pending := p.Counts["queued"] + p.Counts["running"] + p.Counts["retry_wait"]
	rows, err := tx.Query(ctx, `SELECT key,reason,until FROM public.http_limits
		WHERE until>$1 AND (reason='rate_limit' OR $2) ORDER BY until,key`, now, pending > 0)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var l store.ProcessingLimit
		if err := rows.Scan(&l.Key, &l.Reason, &l.Until); err != nil {
			return err
		}
		if !safeLimitKey(l.Key) {
			continue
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

func processingRuns(ctx context.Context, tx pgx.Tx, p *store.Processing) error {
	rows, err := tx.Query(ctx, `SELECT scheduled_at,run_at,reason,coalesce(batch_id,0),coalesce(first_seq,0),coalesce(last_seq,0)
		FROM public.timer_runs ORDER BY run_at DESC,schedule_id DESC,scheduled_at DESC`)
	if err != nil {
		return err
	}
	timers := make(map[int64]*store.Batch)
	for i := range p.History {
		b := &p.History[i]
		if b.Kind == "timer" {
			timers[b.ID] = b
		}
	}
	var id int64
	var r store.TimerRun
	_, err = pgx.ForEachRow(rows, []any{&r.ScheduledAt, &r.RunAt, &r.Reason, &id, &r.FirstSeq, &r.LastSeq}, func() error {
		r.Batch = timers[id]
		p.Runs = append(p.Runs, r)
		return nil
	})
	return err
}
