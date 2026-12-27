//go:build !pgapp

package main

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jtprogru/afterlink/internal/store"
)

func cliTestDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(dir, "секрет #?%")
}

func invoke(t *testing.T, code int, args ...string) string {
	t.Helper()
	var out, diag bytes.Buffer
	if got := run(t.Context(), args, &out, &diag); got != code {
		t.Fatalf("%q: exit=%d, want %d; %q %q", args, got, code, out.String(), diag.String())
	}
	if strings.Contains(out.String()+diag.String(), "секрет") {
		t.Fatal("private argument leaked")
	}
	if code == 1 && (args[0] == "serve" || args[0] == "worker") {
		if diag.Len() != 0 || !strings.Contains(out.String(), "service.failed") || strings.Count(out.String(), "\n") != 1 {
			t.Fatal("ожидалась одна ошибка сервиса только в stdout")
		}
	} else if code != 0 && diag.Len() == 0 {
		t.Fatal("missing diagnostic")
	}
	return out.String()
}

func TestNoImplicitInit(t *testing.T) {
	dir := cliTestDir(t)
	t.Setenv("AFTERLINK_DATA_DIR", dir)
	for _, cmd := range []string{"status", "serve", "worker", "verify", "work-once", "schedule-once", "search status", "search update", "search rebuild", "feeds poll"} {
		args := strings.Fields(cmd)
		invoke(t, 2, args...)
		invoke(t, 1, append(args, "--data-dir", dir)...)
		if _, err := os.Lstat(dir); !os.IsNotExist(err) {
			t.Fatalf("%s created root: %v", cmd, err)
		}
	}
	for _, cmd := range []string{"--help", "--version"} {
		if invoke(t, 0, cmd) == "" {
			t.Fatal("empty", cmd)
		}
	}
	for _, cmd := range []string{"init --data-dir относительный", "init --data-dir /", "init --data-dir=", "imports", "feeds", "search other", "init --data-dir /a --data-dir /b"} {
		if _, err := parse(strings.Fields(cmd)); err == nil {
			t.Errorf("accepted %s", cmd)
		}
	}
	for _, cmd := range []string{"serve --host 0.0.0.0", "status --worker", "serve --port 0", "serve --port 65536", "schedule-once --at 2025-01-02T03:04:05", "schedule-once --at=", "schedule-once --at 2025-01-02T03:04:05+24:00", "schedule-once --at 2025-01-02T03:04:05+01:60"} {
		invoke(t, 2, append(strings.Fields(cmd), "--data-dir", dir)...)
	}
}

func TestOneShotLogging(t *testing.T) {
	t.Setenv("AFTERLINK_LOG_FORMAT", "json")
	t.Setenv("AFTERLINK_LOG_LEVEL", "debug")
	dir := cliTestDir(t)
	invoke(t, 0, "init", "--data-dir", dir)
	for _, cmd := range []string{"work-once", "schedule-once", "search rebuild", "search update", "search status", "verify", "status"} {
		if result := invoke(t, 0, append(strings.Fields(cmd), "--data-dir", dir)...); strings.Contains(result, `"event":`) || result == "" {
			t.Fatal(cmd)
		}
	}
	poll := func(code int, report, diagnostic string) {
		t.Helper()
		var out, diag bytes.Buffer
		if got := run(t.Context(), []string{"feeds", "poll", "--data-dir", dir}, &out, &diag); got != code || out.String() != report || diag.String() != diagnostic {
			t.Fatal("изменён отчёт feeds poll", got)
		}
	}
	poll(0, "Лент: 0; ошибок: 0\n", "")
	s, err := store.Open(t.Context(), dir, false)
	if err != nil {
		t.Fatal(err)
	}
	// A malformed stored URL fails locally, before transport or DNS.
	_, err = s.RegisterSource(t.Context(), store.SourceInput{Host: "example.org", PathPrefix: "/", FeedURL: "invalid-secret", IntervalMinutes: 30})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.ChangeSubscription(t.Context(), 1, 1, "enable", 1); err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	poll(1, "Лента 1: небезопасный адрес или соединение; заблокировано до ручной проверки\nЛент: 1; ошибок: 1\n", "feeds poll: операция не выполнена\n")
}

func TestCleanInstallEmpty(t *testing.T) {
	dir := cliTestDir(t)
	invoke(t, 0, "init", "--data-dir", dir)
	invoke(t, 1, "init", "--data-dir", dir)
	status := invoke(t, 0, "status", "--data-dir", dir)
	for _, key := range []string{"articles", "snapshots", "jobs", "batches", "schedules", "subscriptions", "discoveries", "attempts", "heartbeat_ms"} {
		if !strings.Contains(status, key+"=0") {
			t.Fatal(status)
		}
	}
	invoke(t, 0, "verify", "--data-dir", dir)
	if s := invoke(t, 0, "schedule-once", "--data-dir", dir, "--at", "2000-05-01T04:12:34+03:00"); !strings.Contains(s, "disabled") {
		t.Fatal(s)
	}
	invoke(t, 0, "feeds", "poll", "--data-dir", dir)
	if got := invoke(t, 0, "status", "--data-dir", dir); got != status {
		t.Fatalf("unexpected change %q", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "search.sqlite3")); !os.IsNotExist(err) {
		t.Fatal("implicit index")
	}
	t.Setenv("AFTERLINK_HTTP_MAX_ATTEMPTS", "0")
	invoke(t, 2, "work-once", "--data-dir", dir)
	if got := invoke(t, 0, "status", "--data-dir", dir); got != status {
		t.Fatal("heartbeat on policy error")
	}
}

func TestBindBeforeWorker(t *testing.T) {
	dir := cliTestDir(t)
	invoke(t, 0, "init", "--data-dir", dir)
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := ln.Close(); err != nil {
			t.Error(err)
		}
	})
	t.Setenv("AFTERLINK_LOG_FORMAT", "json")
	if line := invoke(t, 1, "serve", "--data-dir", dir, "--worker", "--port", fmt.Sprint(ln.Addr().(*net.TCPAddr).Port)); !strings.Contains(line, `"stage":"listen"`) {
		t.Fatal("нет этапа отказа")
	}
	if !strings.Contains(invoke(t, 0, "status", "--data-dir", dir), "heartbeat_ms=0") {
		t.Fatal("worker started before listen")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	var buf bytes.Buffer
	if code := run(ctx, []string{"work-once", "--data-dir", dir}, &buf, &buf); code == 0 {
		t.Fatal("cancelled work reported success")
	}
}
