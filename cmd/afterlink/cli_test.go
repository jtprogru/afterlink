package main

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"

	"github.com/jtprogru/afterlink/internal/httpclient"
)

func TestNoImplicitInit(t *testing.T) {
	never := func(context.Context, options, httpclient.Policy, io.Writer, io.Writer) (string, error) {
		t.Fatal("попытка открыть библиотеку с устаревшим параметром")
		return "", nil
	}
	for _, cmd := range []string{"init", "status", "serve", "worker", "verify", "work-once", "schedule-once", "search status", "search update", "search rebuild", "feeds poll", "export articles", "export feeds"} {
		for _, flag := range []string{"--data-dir /secret", "--data-dir=/secret", "--data-dir="} {
			var out, diag bytes.Buffer
			code := runWith(t.Context(), strings.Fields(cmd+" "+flag), &out, &diag, never)
			if code != 2 || out.Len() != 0 || !strings.Contains(diag.String(), "--data-dir") || !strings.Contains(diag.String(), "PostgreSQL") || strings.Contains(diag.String(), "secret") {
				t.Fatal(cmd, code, out.String(), diag.String())
			}
		}
	}
	for _, cmd := range []string{"imports", "feeds", "search other", "schedule-once --at 2025-01-02T03:04:05", "schedule-once --at=", "schedule-once --at 2025-01-02T03:04:05+01:60"} {
		if _, err := parse(strings.Fields(cmd)); err == nil {
			t.Errorf("принята команда %s", cmd)
		}
	}
}
