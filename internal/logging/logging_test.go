package logging

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"
)

func TestFormats(t *testing.T) {
	for _, format := range []string{"", "text", "json"} {
		t.Setenv("AFTERLINK_LOG_FORMAT", format)
		for level, skip := range map[string]int{"debug": 0, "": 1, "info": 1, "warn": 2, "error": 3} {
			t.Setenv("AFTERLINK_LOG_LEVEL", level)
			var out bytes.Buffer
			l, asJSON, err := New(&out, "serve", "postgres")
			if err != nil || asJSON != (format == "json") {
				t.Fatal(err)
			}
			ctx := WithLogger(t.Context(), l)
			for _, sev := range []slog.Level{slog.LevelDebug, slog.LevelInfo, slog.LevelWarn, slog.LevelError} {
				From(ctx).Log(ctx, sev, "Проверка", "component", "web", "event", "http.request", "status", 200)
			}
			if bytes.Count(out.Bytes(), []byte("\n")) != 4-skip {
				t.Fatal(level, format)
			}
			for line := range strings.Lines(out.String()) {
				if !asJSON {
					if !strings.Contains(line, "Z level=") || !strings.Contains(line, "command=serve storage=postgres") {
						t.Fatal(line)
					}
					continue
				}
				var event map[string]any
				if json.Unmarshal([]byte(line), &event) != nil || len(event) != 8 || event["status"] != float64(200) || strings.Count(line, `":`) != 8 {
					t.Fatal(line)
				}
				if ts, err := time.Parse(time.RFC3339Nano, event["time"].(string)); err != nil || ts.Location() != time.UTC {
					t.Fatal(line)
				}
			}
		}
	}
}

func TestIsolation(t *testing.T) {
	if From(t.Context()).Enabled(t.Context(), slog.LevelError) {
		t.Fatal("unexpected default logger")
	}
	for _, name := range []string{"serve", "worker"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var out bytes.Buffer
			l, _, err := New(&out, name, "postgres")
			if err != nil {
				t.Fatal(err)
			}
			ctx := WithLogger(t.Context(), l)
			From(ctx).Error("Ошибка")
			if !strings.Contains(out.String(), name) {
				t.Fatal("mixed output")
			}
			l, _, err = New(io.MultiWriter(new(bytes.Buffer), failedWriter{}), name, "postgres")
			if err != nil {
				t.Fatal(err)
			}
			l.Error("Ошибка")
		})
	}
}

type failedWriter struct{}

func (failedWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }
