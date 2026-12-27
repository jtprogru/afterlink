package main

import (
	"context"
	"errors"
	"time"

	"github.com/jtprogru/afterlink/internal/logging"
	"github.com/jtprogru/afterlink/internal/store"
)

type stageError struct {
	stage string
	error
}

func (e *stageError) Unwrap() error { return e.error }
func atStage(stage string, err error) error {
	if err == nil {
		return nil
	}
	return &stageError{stage, err}
}

// pgx session cleanup can join a cancellation with a separate close failure.
func onlyCancellation(err error) bool {
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		for _, cause := range joined.Unwrap() {
			if !onlyCancellation(cause) {
				return false
			}
		}
		return true
	}
	if cause := errors.Unwrap(err); cause != nil {
		return onlyCancellation(cause)
	}
	return err == context.Canceled
}

func serviceResult(ctx context.Context, o options, err error, duration time.Duration) int {
	component := "server"
	if o.command == "worker" {
		component = "worker"
	}
	l := logging.From(ctx).With("component", component, "duration_ms", duration.Milliseconds())
	if err == nil {
		reason := "completed"
		if ctx.Err() != nil {
			reason = "cancelled"
		}
		l.Info("Сервис остановлен", "event", "service.stopped", "reason", reason)
		return 0
	}
	stage, reason := "run", "unknown"
	var failed *stageError
	if errors.As(err, &failed) {
		stage, err = failed.stage, failed.error
	}
	switch {
	case errors.Is(err, store.ErrUpgradeRequired):
		reason = "upgrade_required"
	case errors.Is(err, store.ErrBinding):
		reason = "binding"
		if stage == "open" {
			stage = "binding"
		}
	case errors.Is(err, store.ErrCleanupPending):
		reason = "cleanup_pending"
	case errors.Is(err, store.ErrBucket):
		reason = "bucket"
	case errors.Is(err, store.ErrDatabase):
		reason = "database"
	case store.IsBusy(err):
		reason = "busy"
	case errors.Is(err, context.Canceled):
		reason = "cancelled"
	case errors.Is(err, context.DeadlineExceeded):
		reason = "timeout"
	}
	msg := "Работа сервиса прервана"
	if stage == "listen" {
		msg = "не удалось занять локальный порт"
	}
	l.Error(msg, "event", "service.failed", "stage", stage, "reason", reason)
	return 1
}
