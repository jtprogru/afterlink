package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jtprogru/afterlink/internal/logging"
	"github.com/jtprogru/afterlink/internal/store"
)

func TestServeOrder(t *testing.T) {
	for _, format := range []string{"text", "json"} {
		for _, level := range []string{"info", "warn"} {
			for _, worker := range []bool{false, true} {
				t.Setenv("AFTERLINK_LOG_FORMAT", format)
				t.Setenv("AFTERLINK_LOG_LEVEL", level)
				var out bytes.Buffer
				l, isJSON, err := logging.New(&out, "serve", "postgres")
				if err != nil {
					t.Fatal(err)
				}
				ctx, cancel := context.WithCancel(logging.WithLogger(t.Context(), l))
				o := options{command: "serve", worker: worker, jsonLogs: isJSON, resumed: 2}
				err = serve(ctx, o, &out, time.Second, func(string) (http.Handler, error) {
					if !worker {
						cancel()
					}
					return http.NotFoundHandler(), nil
				}, func(ctx context.Context) error {
					logging.From(ctx).Info("Старт", "event", "worker.ready")
					cancel()
					return nil
				})
				cancel()
				if err != nil {
					t.Fatal(err)
				}
				lines := strings.Split(strings.TrimSpace(out.String()), "\n")
				if format == "text" {
					if !strings.HasPrefix(lines[0], "Afterlink: http://127.0.0.1:") {
						t.Fatal("нет адреса")
					}
					lines = lines[1:]
				} else {
					for i, line := range lines {
						var v map[string]any
						if json.Unmarshal([]byte(line), &v) != nil || i == 0 && v["address"] == nil {
							t.Fatal("нет JSON-адреса")
						}
					}
					if level == "warn" {
						lines = lines[1:]
					}
				}
				if level == "warn" {
					if len(lines) != 0 {
						t.Fatal("порог не применён")
					}
					continue
				}
				if len(lines) == 0 || !strings.Contains(lines[0], "server.ready") || !strings.Contains(lines[0], "cleanups_resumed") || worker && (len(lines) != 2 || !strings.Contains(lines[1], "worker.ready")) {
					t.Fatal("порядок запуска")
				}
			}
		}
	}
}

func TestWorkerShutdownDuringStartup(t *testing.T) {
	for _, closeErr := range []error{nil, store.ErrBucket} {
		ctx, cancel := context.WithCancel(t.Context())
		err := serve(ctx, options{worker: true}, new(bytes.Buffer), time.Second, func(string) (http.Handler, error) { return http.NotFoundHandler(), nil }, func(context.Context) error { cancel(); return errors.Join(context.Canceled, closeErr) })
		cancel()
		if !errors.Is(err, closeErr) {
			t.Fatal("неверный итог остановки", err)
		}
	}
}

func TestPrimaryFailure(t *testing.T) {
	t.Setenv("AFTERLINK_LOG_FORMAT", "text")
	var out bytes.Buffer
	l, _, err := logging.New(&out, "worker", "postgres")
	if err != nil {
		t.Fatal(err)
	}
	ctx := logging.WithLogger(t.Context(), l)
	first := atStage("indexer", store.ErrDatabase)
	second := atStage("queue", store.ErrBucket)
	if serviceResult(ctx, options{command: "worker"}, errors.Join(first, second), 0) != 1 || !strings.Contains(out.String(), "stage=indexer reason=database") {
		t.Fatal("причина соседнего сбоя приписана индексатору")
	}
}

func TestBuildFailure(t *testing.T) {
	var out bytes.Buffer
	l, _, err := logging.New(&out, "serve", "postgres")
	if err != nil {
		t.Fatal(err)
	}
	ctx := logging.WithLogger(t.Context(), l)
	o := options{command: "serve", worker: true}
	err = serve(ctx, o, &out, time.Second, func(string) (http.Handler, error) { return nil, errors.New("secret") }, nil)
	if serviceResult(ctx, o, err, 0) != 1 || strings.Contains(out.String(), "secret") || strings.Contains(out.String(), "Afterlink:") || !strings.Contains(out.String(), "service.failed") || strings.Contains(out.String(), "server.ready") {
		t.Fatal("ложная готовность")
	}
}
