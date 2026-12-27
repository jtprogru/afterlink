package logging

import (
	"context"
	"log/slog"
	"sync"
	"time"
)

// WorkerStats is shared only by the consumers of a single background run.
type WorkerStats struct {
	mu       sync.Mutex
	interval counts
}

type counts struct {
	checks, claimed, published, deferred, failed, indexed, feeds int
	last                                                         time.Time
}

type statsKey struct{}

func WithWorkerStats(ctx context.Context) context.Context {
	return context.WithValue(ctx, statsKey{}, new(WorkerStats))
}

// Stats returns nil for web requests and one-shot commands. Updates then do nothing.
func Stats(ctx context.Context) *WorkerStats {
	s, _ := ctx.Value(statsKey{}).(*WorkerStats)
	return s
}

func (s *WorkerStats) QueueCheck(taken bool, at time.Time) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.interval.checks++
	s.interval.last = at
	if taken {
		s.interval.claimed++
	}
}

func (s *WorkerStats) Finished(outcome string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch outcome {
	case "published":
		s.interval.published++
	case "retry_wait", "waiting_gate":
		s.interval.deferred++
	case "failed":
		s.interval.failed++
	}
}

func (s *WorkerStats) Indexed() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.interval.indexed++
	s.mu.Unlock()
}
func (s *WorkerStats) FeedChecked() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.interval.feeds++
	s.mu.Unlock()
}

func (s *WorkerStats) take() counts {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.interval
	s.interval = counts{last: c.last}
	return c
}

// Report drains one interval, without holding the counter lock during output.
func (s *WorkerStats) Report(ctx context.Context, stopped bool) {
	c := s.take()
	event, msg := "worker.summary", "Итоги работы обработчика"
	switch {
	case stopped:
		event, msg = "worker.stopped", "Обработчик остановлен"
	case c.checks == 0:
		msg = "Очередь не проверялась за интервал"
	case c.claimed == 0:
		msg = "Нет доступных заданий за интервал"
	}
	attrs := []slog.Attr{
		slog.String("component", "worker"), slog.String("event", event),
		slog.Int("queue_checks", c.checks), slog.Int("claimed", c.claimed), slog.Int("published", c.published),
		slog.Int("deferred", c.deferred), slog.Int("failed", c.failed), slog.Int("indexed", c.indexed), slog.Int("feeds_checked", c.feeds),
	}
	if !c.last.IsZero() {
		attrs = append(attrs, slog.Time("last_queue_check_at", c.last.UTC()))
	}
	From(ctx).LogAttrs(ctx, slog.LevelInfo, msg, attrs...)
}
