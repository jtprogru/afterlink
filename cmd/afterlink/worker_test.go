package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestLogConfiguration(t *testing.T) {
	args := []string{"worker"}
	if localLibrary {
		args = append(args, "--data-dir", t.TempDir())
	}
	for _, key := range []string{"AFTERLINK_LOG_LEVEL", "AFTERLINK_LOG_FORMAT"} {
		t.Run(key, func(t *testing.T) {
			t.Setenv(key, "secret")
			var out, diag bytes.Buffer
			if run(t.Context(), args, &out, &diag) != 2 || out.Len() != 0 || !strings.Contains(diag.String(), key) || strings.Contains(diag.String(), "secret") {
				t.Fatal("неверная проверка настроек журнала")
			}
			if run(t.Context(), []string{"--help"}, &out, &diag) != 0 {
				t.Fatal("справка зависит от настроек")
			}
		})
	}
}

func TestWorkerCLI(t *testing.T) {
	if !strings.Contains(usage, "\n  worker ") {
		t.Error("в справке нет команды worker")
	}
	args := []string{"worker"}
	if localLibrary {
		args = append(args, "--data-dir", t.TempDir())
	}
	if strings.Contains(usage, "--poll-feeds") == localLibrary {
		t.Error("справка об опросе не соответствует сборке")
	}
	if _, err := parse(append(args, "--poll-feeds")); (err == nil) == localLibrary {
		t.Error("опрос доступен только отдельному worker в pgapp", err)
	}
	for _, flags := range []string{"--port 8000", "--worker", "--at 2030-01-02T00:00:00Z", "extra", "--poll-feeds --poll-feeds"} {
		if _, err := parse(append(args, strings.Fields(flags)...)); err == nil {
			t.Errorf("worker принял %s", flags)
		}
	}
	t.Setenv("PGPASSWORD", "")
	t.Setenv("AFTERLINK_HTTP_MAX_ATTEMPTS", "0")
	var out, diag bytes.Buffer
	if code := run(t.Context(), args, &out, &diag); code != 2 || out.Len() != 0 || !strings.Contains(diag.String(), "AFTERLINK_HTTP_MAX_ATTEMPTS") {
		t.Fatalf("ожидалась проверка HTTP до открытия библиотеки: %d %q %q", code, out.String(), diag.String())
	}
}
