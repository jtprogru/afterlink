//go:build pgapp

package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jtprogru/afterlink/internal/httpclient"
	"github.com/jtprogru/afterlink/internal/logging"
)

func TestPostgresCLI(t *testing.T) {
	t.Setenv("PGPASSWORD", "")
	t.Setenv("PGHOST", "secret-host.invalid")
	t.Setenv("AFTERLINK_DATA_DIR", "secret-path")
	call := func(want int, args string) string {
		t.Helper()
		var out, diag bytes.Buffer
		code := run(t.Context(), strings.Fields(args), &out, &diag)
		if strings.Contains(out.String()+diag.String(), "одноразов") {
			t.Error("CLI указывает только одноразовую установку")
		}
		if code != want || code != 0 && (diag.Len() == 0 || out.Len() != 0) || strings.Contains(out.String()+diag.String(), "secret") {
			t.Fatalf("небезопасный вывод или неверный код %d вместо %d", code, want)
		}
		return out.String()
	}
	if help := call(0, "--help"); !strings.Contains(help, "PostgreSQL") || strings.Contains(help, "--data-dir") {
		t.Fatal("помощь SQLite в сборке PostgreSQL")
	}
	if v := call(0, "--version"); !strings.Contains(v, "pgapp") {
		t.Fatal("сборка не различима")
	}
	for _, args := range []string{"init", "serve --port 0 --worker", "worker", "work-once", "schedule-once --at 2030-01-02T00:00:00Z", "feeds poll", "status", "verify", "export feeds --format atom --output /secret-path", "export articles --output /secret-path", "search status", "search update", "search rebuild"} {
		if _, err := parse(strings.Fields(args)); err != nil {
			t.Errorf("команда не принята: %s", args)
		}
		call(2, args)
		if _, err := parse(strings.Fields(args + " --data-dir /secret-path")); err == nil {
			t.Error("принят --data-dir")
		}
	}
	for _, args := range []string{"serve --port 65536", "serve --host 0.0.0.0", "serve --worker --poll-feeds", "status --worker", "schedule-once --at 2025-01-02T03:04:05+24:00", "export articles --output relative", "export feeds --format rss --format atom --output /abc", "export feeds --format xml --output /abc"} {
		if _, err := parse(strings.Fields(args)); err == nil {
			t.Errorf("неверный вызов %s", args)
		}
	}
}

func TestAppConfigCompose(t *testing.T) {
	for key, value := range map[string]string{
		"AFTERLINK_INSTALLATION": "compose", "PGAPPNAME": "other",
		"PGDATABASE": "afterlink_test", "PGHOST": "127.0.0.1", "PGPORT": "15432",
		"PGUSER": "afterlink", "PGPASSWORD": "synthetic", "PGSERVICE": "",
		"S3_BUCKET": "afterlink-test", "AWS_ENDPOINT_URL_S3": "http://127.0.0.1:19000", "AWS_REGION": "us-east-1",
		"AWS_ACCESS_KEY_ID": "synthetic", "AWS_SECRET_ACCESS_KEY": "synthetic",
	} {
		t.Setenv(key, value)
	}
	var out, diag bytes.Buffer
	t.Setenv("AFTERLINK_LOG_FORMAT", "json")
	calls := 0
	exec := func(ctx context.Context, o options, policy httpclient.Policy, out, _ io.Writer) (string, error) {
		cfg, bucket, err := appConfig(o.command)
		if err != nil {
			t.Fatal(err)
		}
		cfg.DialFunc = func(_ context.Context, network, addr string) (net.Conn, error) {
			calls++
			if network != "tcp" || addr != "127.0.0.1:15432" {
				t.Fatal(network, addr)
			}
			return nil, errors.New("synthetic")
		}
		return executeConfigured(ctx, o, policy, out, cfg, bucket)
	}
	if code := runWith(t.Context(), []string{"worker"}, &out, &diag, exec); code != 1 || calls != 1 || diag.Len() != 0 || !strings.Contains(out.String(), `"stage":"connect"`) || strings.Contains(out.String(), "synthetic") {
		t.Fatal("ошибка открытия не попала в журнал сервиса")
	}
	for _, tc := range []struct{ command, readOnly, app string }{
		{"worker", "off", "afterlink-worker"}, {"serve", "off", ""}, {"status", "on", ""},
		{"search status", "on", ""}, {"verify", "on", ""}, {"export feeds", "on", ""}, {"export articles", "on", ""},
	} {
		cfg, _, err := appConfig(tc.command)
		if err != nil || cfg.RuntimeParams["application_name"] != tc.app || cfg.RuntimeParams["default_transaction_read_only"] != tc.readOnly {
			t.Errorf("неверные настройки %s: %v", tc.command, err)
		}
	}
}

func TestBackgroundCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	wait := func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }
	if err := runConsumers(ctx, consumer{"queue", wait}, consumer{"indexer", wait}); err != nil {
		t.Fatal(err)
	}
}

func TestBackgroundSummary(t *testing.T) {
	t.Setenv("AFTERLINK_LOG_FORMAT", "text")
	t.Setenv("AFTERLINK_LOG_LEVEL", "info")
	synctest.Test(t, func(t *testing.T) {
		var out bytes.Buffer
		l, _, err := logging.New(&out, "worker", "postgres")
		if err != nil {
			t.Fatal(err)
		}
		ctx := logging.WithWorkerStats(logging.WithLogger(t.Context(), l))
		err = runConsumers(ctx, consumer{"queue", func(ctx context.Context) error {
			logging.Stats(ctx).QueueCheck(false, time.Now())
			time.Sleep(10*time.Minute + time.Second)
			logging.Stats(ctx).Finished("failed")
			return nil
		}})
		if err != nil || strings.Count(out.String(), "event=worker.summary") != 2 || strings.Count(out.String(), "last_queue_check_at=") != 3 || !strings.Contains(out.String(), "Нет доступных заданий") || !strings.Contains(out.String(), "не проверялась") || strings.Count(out.String(), "failed=1") != 1 {
			t.Fatal("неверная сводка")
		}
	})
}

func TestBackgroundFailure(t *testing.T) {
	stopped := make(chan struct{}, 2)
	wait := func(ctx context.Context) error {
		<-ctx.Done()
		stopped <- struct{}{}
		return ctx.Err()
	}
	var out bytes.Buffer
	t.Setenv("AFTERLINK_LOG_FORMAT", "text")
	t.Setenv("AFTERLINK_LOG_LEVEL", "info")
	l, _, err := logging.New(&out, "worker", "postgres")
	if err != nil {
		t.Fatal(err)
	}
	ctx := logging.WithLogger(t.Context(), l)
	err = runConsumers(ctx, consumer{"queue", wait}, consumer{"indexer", wait}, consumer{"poller", func(context.Context) error { return context.DeadlineExceeded }})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	serviceResult(ctx, options{command: "worker"}, err, 0)
	if strings.Count(out.String(), "level=ERROR") != 1 || !strings.Contains(out.String(), "stage=poller") || strings.Count(out.String(), "event=consumer.stopped") != 3 {
		t.Fatal("потерян источник остановки")
	}
	if len(stopped) != 2 {
		t.Fatal("не все фоновые задачи освободили свои сессии")
	}
}
