// Package logging configures the service log for a single command invocation.
package logging

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"time"
)

// New reads the service settings once. The second result selects JSON startup output.
func New(out io.Writer, command, storage string) (*slog.Logger, bool, error) {
	var level slog.Level
	switch os.Getenv("AFTERLINK_LOG_LEVEL") {
	case "", "info":
	case "debug":
		level = slog.LevelDebug
	case "warn":
		level = slog.LevelWarn
	case "error":
		level = slog.LevelError
	default:
		return nil, false, errors.New("AFTERLINK_LOG_LEVEL: debug, info, warn или error")
	}
	opts := &slog.HandlerOptions{Level: level, ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
		if a.Value.Kind() == slog.KindTime {
			a.Value = slog.StringValue(a.Value.Time().UTC().Format(time.RFC3339Nano))
		}
		return a
	}}
	format := os.Getenv("AFTERLINK_LOG_FORMAT")
	var h slog.Handler
	switch format {
	case "", "text":
		h = slog.NewTextHandler(out, opts)
	case "json":
		h = slog.NewJSONHandler(out, opts)
	default:
		return nil, false, errors.New("AFTERLINK_LOG_FORMAT: text или json")
	}
	return slog.New(h).With("command", command, "storage", storage), format == "json", nil
}

type loggerKey struct{}

var discard = slog.New(slog.DiscardHandler)

func WithLogger(ctx context.Context, l *slog.Logger) context.Context {
	return context.WithValue(ctx, loggerKey{}, l)
}

// From does not enable service events for one-shot commands.
func From(ctx context.Context) *slog.Logger {
	if l, ok := ctx.Value(loggerKey{}).(*slog.Logger); ok {
		return l
	}
	return discard
}
