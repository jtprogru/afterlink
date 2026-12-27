// Package worker runs the persistent article queue, one job at a time.
package worker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jtprogru/afterlink/internal/article"
	"github.com/jtprogru/afterlink/internal/httpclient"
	"github.com/jtprogru/afterlink/internal/logging"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

type Worker struct {
	s       *store.Store
	client  *httpclient.Client
	now     func() time.Time
	convert func(context.Context, *source.Document, string) ([]byte, error)
}

func New(s *store.Store, client *httpclient.Client) *Worker {
	now := client.Now
	if now == nil {
		now = time.Now
	}
	return &Worker{s: s, client: client, now: now, convert: func(ctx context.Context, d *source.Document, original string) ([]byte, error) {
		return article.MarkdownDocument(ctx, d.Body, d.Meta.Title, original, d.Meta.Complexity, d.Meta.Labels)
	}}
}

func wait(ctx context.Context, delay time.Duration) error {
	t := time.NewTimer(delay)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Once never waits for another job or a retry deadline.
func (w *Worker) Once(ctx context.Context) (string, error) {
	result, idle, err := w.step(ctx, false)
	if idle != nil {
		idle.log(ctx)
	}
	return result, err
}

func (w *Worker) Run(ctx context.Context) error {
	var last *idleState
	var logged time.Time
	for ctx.Err() == nil {
		_, idle, err := w.step(ctx, true)
		if err != nil {
			if ctx.Err() != nil && errors.Is(err, context.Canceled) {
				return nil
			}
			return err
		}
		if idle == nil {
			last = nil
			continue
		}
		if last == nil || *idle != *last || w.now().Sub(logged) >= time.Minute {
			idle.log(ctx)
			last, logged = idle, w.now()
		}
		if wait(ctx, time.Second) != nil {
			break
		}
	}
	return nil
}

type idleState struct {
	jobs, groups int
	next         int64
}

func (s idleState) log(ctx context.Context) {
	attrs := []slog.Attr{slog.String("component", "queue"), slog.String("event", "queue.idle"),
		slog.Int("jobs", s.jobs), slog.Int("groups", s.groups)}
	if s.next > 0 {
		attrs = append(attrs, slog.Time("next_at", time.UnixMilli(s.next).UTC()))
	}
	logging.From(ctx).LogAttrs(ctx, slog.LevelInfo, "Нет доступных заданий", attrs...)
}

func (w *Worker) idle(ctx context.Context) (string, *idleState, error) {
	rows, err := w.s.DB.QueryContext(ctx, `SELECT count(*),coalesce(l.key,''),coalesce(l.until,0),coalesce(min(nullif(j.next_at,0)),0)
		FROM jobs j JOIN articles a ON a.id=j.article_id
		LEFT JOIN http_limits l ON l.key=a.adapter AND l.until>? AND j.html_id IS NULL
		WHERE j.state IN ('queued','retry_wait','running') GROUP BY l.key,l.until ORDER BY l.until,l.key`, w.now().UnixMilli())
	if err != nil {
		return "", nil, err
	}
	defer func() { _ = rows.Close() }()
	var state idleState
	var limits []string
	for rows.Next() {
		var n int
		var site string
		var until, retry int64
		if err := rows.Scan(&n, &site, &until, &retry); err != nil {
			return "", nil, err
		}
		state.jobs += n
		if site != "" {
			limits = append(limits, site+" до "+deadline(until))
			retry = until
		}
		if retry > 0 && (state.next == 0 || retry < state.next) {
			state.next = retry
		}
	}
	if err := rows.Err(); err != nil {
		return "", nil, err
	}
	state.groups = len(limits)
	switch {
	case state.jobs == 0:
		return "Очередь пуста", &state, nil
	case state.groups > 0:
		return fmt.Sprintf("Паузы HTTP: %s. Всего заданий: %d", strings.Join(limits, "; "), state.jobs), &state, nil
	case state.next > 0:
		return fmt.Sprintf("Ожидание срока до %s, заданий: %d", deadline(state.next), state.jobs), &state, nil
	default:
		return fmt.Sprintf("Нет доступных заданий, в работе или на паузе: %d", state.jobs), &state, nil
	}
}

func deadline(ms int64) string { return time.UnixMilli(ms).UTC().Format(time.RFC3339Nano) }

func (w *Worker) step(parent context.Context, graceful bool) (string, *idleState, error) {
	if err := w.s.Heartbeat(parent, w.now); err != nil {
		return "", nil, err
	}
	j, err := w.s.Claim(parent, w.now)
	if err != nil {
		return "", nil, err
	}
	if j.ID == 0 {
		return w.idle(parent)
	}

	base := parent
	if graceful {
		base = context.WithoutCancel(parent)
	}
	if j.BatchID > 0 {
		base = logging.WithLogger(base, logging.From(base).With("batch_id", j.BatchID))
	}
	ctx, cancel := context.WithCancelCause(base)
	defer cancel(nil)
	if graceful {
		// The grace period must expire even if renewal is blocked on SQLite.
		stop := context.AfterFunc(parent, func() {
			if wait(ctx, 5*time.Second) == nil {
				cancel(nil)
			}
		})
		defer stop()
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		w.renew(ctx, j, cancel)
	}()
	started := time.Now()
	log := logging.From(ctx).With("job_id", j.ID)
	t := task{Worker: w, j: j, log: log.With("component", "queue")}
	t.log.Info("Задание взято", "event", "job.claimed", "attempts_used", j.Attempts, "max_attempts", w.client.Policy.MaxAttempts)
	result, err := t.process(logging.WithLogger(ctx, log))
	// Отмена для остановки продления не должна менять причину ошибки обработки.
	if errors.Is(err, context.Canceled) && ctx.Err() != nil {
		err = context.Cause(ctx)
	}
	if err != nil && t.result.outcome == "" {
		t.result.outcome, t.result.reason = publicationError(ctx, err)
		if store.IsBusy(err) {
			t.result.reason = "busy"
		}
	}
	cancel(nil)
	<-done
	work := store.Work{Publication: store.Publication{JobID: j.ID}, Attempts: t.j.Attempts}
	t.result.finish(ctx, work, w.client.Policy.MaxAttempts, time.Since(started), err)
	if errors.Is(err, store.ErrLease) {
		result, err = "Захват утрачен", nil
	}
	if err != nil {
		return "", nil, err
	}
	return fmt.Sprintf("Задание %d: %s", j.ID, result), nil, nil
}

// Keep a copy of the lease: the processing goroutine advances its own checkpoint.
func (w *Worker) renew(ctx context.Context, j store.Job, cancel context.CancelCauseFunc) {
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			err := w.s.Renew(ctx, j, w.now)
			if err == nil {
				err = w.s.Heartbeat(ctx, w.now)
			}
			if err != nil {
				cancel(err)
				return
			}
		}
	}
}
