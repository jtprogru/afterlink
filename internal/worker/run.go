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
	if idle && err == nil {
		slog.Info(result)
	}
	return result, err
}

func (w *Worker) Run(ctx context.Context) error {
	slog.Info("Обработчик запущен")
	defer slog.Info("Обработчик остановлен")
	var last string
	var logged time.Time
	for ctx.Err() == nil {
		result, idle, err := w.step(ctx, true)
		if err != nil {
			if ctx.Err() != nil && errors.Is(err, context.Canceled) {
				return nil
			}
			return err
		}
		if !idle {
			last = ""
			continue
		}
		if result != last || w.now().Sub(logged) >= time.Minute {
			slog.Info(result)
			last, logged = result, w.now()
		}
		if wait(ctx, time.Second) != nil {
			break
		}
	}
	return nil
}

func (w *Worker) idle(ctx context.Context) (string, error) {
	rows, err := w.s.DB.QueryContext(ctx, `SELECT count(*),coalesce(l.key,''),coalesce(l.until,0),coalesce(min(nullif(j.next_at,0)),0)
		FROM jobs j JOIN articles a ON a.id=j.article_id
		LEFT JOIN http_limits l ON l.key=a.adapter AND l.until>? AND j.html_id IS NULL
		WHERE j.state IN ('queued','retry_wait','running') GROUP BY l.key,l.until ORDER BY l.until,l.key`, w.now().UnixMilli())
	if err != nil {
		return "", err
	}
	defer func() { _ = rows.Close() }()
	var count int
	var next int64
	var limits []string
	for rows.Next() {
		var n int
		var site string
		var until, retry int64
		if err := rows.Scan(&n, &site, &until, &retry); err != nil {
			return "", err
		}
		count += n
		if site != "" {
			limits = append(limits, site+" до "+deadline(until))
		} else {
			next = retry
		}
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	switch {
	case count == 0:
		return "Очередь пуста", nil
	case len(limits) > 0:
		return fmt.Sprintf("Паузы HTTP: %s. Всего заданий: %d", strings.Join(limits, "; "), count), nil
	case next > 0:
		return fmt.Sprintf("Ожидание срока до %s, заданий: %d", deadline(next), count), nil
	default:
		return fmt.Sprintf("Нет доступных заданий, в работе или на паузе: %d", count), nil
	}
}

func deadline(ms int64) string { return time.UnixMilli(ms).UTC().Format(time.RFC3339Nano) }

func (w *Worker) step(parent context.Context, graceful bool) (string, bool, error) {
	if err := w.s.Heartbeat(parent, w.now); err != nil {
		return "", false, err
	}
	j, err := w.s.Claim(parent, w.now)
	if err != nil {
		return "", false, err
	}
	if j.ID == 0 {
		result, err := w.idle(parent)
		return result, true, err
	}

	base := parent
	if graceful {
		base = context.WithoutCancel(parent)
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
	t := task{Worker: w, j: j, log: slog.With("job", j.ID, "article", j.ArticleID, "batch", j.BatchID, "mode", j.Operation)}
	t.log.Info("Начало обработки", "stage", j.Stage)
	result, err := t.process(ctx)
	cancel(nil)
	<-done
	if errors.Is(err, context.Canceled) {
		err = context.Cause(ctx)
	}
	if errors.Is(err, store.ErrLease) {
		result, err = "Захват утрачен", nil
	}
	if err != nil {
		t.log.Error("Обработка прервана", "stage", t.j.Stage, "attempt", t.j.Attempts, "duration", time.Since(started))
		return "", false, err
	}
	t.log.Info(result, "stage", t.j.Stage, "attempt", t.j.Attempts, "duration", time.Since(started))
	return fmt.Sprintf("Задание %d: %s", j.ID, result), false, nil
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
