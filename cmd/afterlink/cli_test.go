//go:build !pgapp

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNoImplicitInit(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "секрет #?%")
	t.Setenv("AFTERLINK_DATA_DIR", dir)
	for _, cmd := range []string{"status", "serve", "worker", "verify", "work-once", "schedule-once", "search status", "search update", "search rebuild", "feeds poll"} {
		var out, diag bytes.Buffer
		args := strings.Fields(cmd)
		if code := run(t.Context(), args, &out, &diag); code != 2 || out.Len() != 0 || !strings.Contains(diag.String(), "--data-dir") || strings.Contains(diag.String(), "секрет") {
			t.Fatal(cmd, code, out.String(), diag.String())
		}
		if o, err := parse(append(args, "--data-dir", dir)); err != nil || o.command != cmd || o.dir != dir {
			t.Fatal(cmd, err)
		}
	}
	if _, err := os.Lstat(dir); !os.IsNotExist(err) {
		t.Fatal("создан каталог без явного init", err)
	}
	for _, cmd := range []string{"--help", "--version"} {
		var out, diag bytes.Buffer
		if code := run(t.Context(), []string{cmd}, &out, &diag); code != 0 || out.Len() == 0 || diag.Len() != 0 {
			t.Fatal(cmd, code)
		}
	}
	for _, cmd := range []string{"init --data-dir относительный", "init --data-dir /", "init --data-dir=", "imports", "feeds", "search other", "init --data-dir /a --data-dir /b"} {
		if _, err := parse(strings.Fields(cmd)); err == nil {
			t.Errorf("принята команда %s", cmd)
		}
	}
	for _, cmd := range []string{"serve --host 0.0.0.0", "status --worker", "serve --port 0", "serve --port 65536", "schedule-once --at 2025-01-02T03:04:05", "schedule-once --at=", "schedule-once --at 2025-01-02T03:04:05+24:00", "schedule-once --at 2025-01-02T03:04:05+01:60"} {
		if _, err := parse(append(strings.Fields(cmd), "--data-dir", dir)); err == nil {
			t.Errorf("принята команда %s", cmd)
		}
	}
}
