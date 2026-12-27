package main

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/jtprogru/afterlink/internal/logging"
)

type consumer struct {
	name string
	run  func(context.Context) error
}

func runConsumers(ctx context.Context, consumers ...consumer) error {
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	done := make(chan error, len(consumers))
	l := logging.From(ctx)
	pollFeeds := slices.ContainsFunc(consumers, func(c consumer) bool { return c.name == "poller" })
	l.Info("Обработчик готов", "component", "worker", "event", "worker.ready", "version", version, "poll_feeds", pollFeeds)
	for _, c := range consumers {
		go func() {
			log := l.With("component", c.name)
			log.Info("Цикл запущен", "event", "consumer.started")
			start := time.Now()
			err := c.run(ctx)
			reason := "completed"
			if ctx.Err() != nil && (err == nil || onlyCancellation(err)) {
				err = nil
				reason = "cancelled"
			} else if err != nil {
				reason = "failed"
			}
			log.Info("Цикл остановлен", "event", "consumer.stopped", "reason", reason, "duration_ms", time.Since(start).Milliseconds())
			done <- atStage(c.name, err)
		}()
	}
	stats := logging.Stats(ctx)
	var tick <-chan time.Time
	var ticker *time.Ticker
	if stats != nil {
		ticker = time.NewTicker(5 * time.Minute)
		tick = ticker.C
	}
	var first error
wait:
	for {
		select {
		case first = <-done:
			break wait
		case <-tick:
			stats.Report(ctx, false)
		}
	}
	if ticker != nil {
		ticker.Stop()
	}
	stop()
	for range consumers[1:] {
		first = errors.Join(first, <-done)
	}
	if stats != nil {
		stats.Report(ctx, true)
	}
	return first
}
