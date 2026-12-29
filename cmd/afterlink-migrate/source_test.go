//go:build slice

package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jtprogru/afterlink/internal/pgconfig"
	"github.com/jtprogru/afterlink/internal/store"
)

func TestRejectUnknownFormatBeforeTarget(t *testing.T) {
	t.Setenv("PGHOST", "private-host.invalid")
	t.Setenv("PGDATABASE", "afterlink_slice")
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "private-source")
	if err := store.Init(t.Context(), dir); err != nil {
		t.Fatal(err)
	}
	args := []string{"--from-dir", dir, "--dry-run"}
	var out, diag bytes.Buffer
	if code := run(t.Context(), args, &out, &diag); code != 1 || !strings.Contains(diag.String(), pgconfig.ErrSettings.Error()) || strings.Contains(diag.String(), "private-") {
		t.Fatal(code, out.String(), diag.String())
	}
	s, err := store.Open(t.Context(), dir, false)
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.Writer.ExecContext(t.Context(), `CREATE TABLE private_data(id INTEGER)`)
	if err = errors.Join(err, s.Close()); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(filepath.Join(dir, "afterlink.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	diag.Reset()
	if code := run(t.Context(), args, &out, &diag); code != 1 || out.Len() != 0 || !strings.Contains(diag.String(), "исходн") || strings.Contains(diag.String(), "private-") {
		t.Fatal(code, out.String(), diag.String())
	}
	after, err := os.ReadFile(filepath.Join(dir, "afterlink.sqlite3"))
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("база изменилась", err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 3 {
		t.Fatal(entries, err)
	}
}
