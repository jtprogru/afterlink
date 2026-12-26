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

func TestArguments(t *testing.T) {
	for _, args := range [][]string{
		nil, {"--from-dir", "relative"}, {"--from-dir", "/"}, {"--dry-run", "--from-dir", "relative"},
		{"--dry-run=false", "--from-dir", "/tmp"}, {"--dry-run", "--from-dir", "/tmp", "other"},
		{"--dry-run", "--from-dir", "/tmp", "--from-dir", "/tmp"},
		{"--dry-run", "--from-dir=/tmp", "--dry-run"},
		{"--dry-run", "--from-dir=/a", "--from-dir=/b"},
		{"--from-dir=/tmp", "--compare="}, {"--from-dir=/tmp", "--compare=   "},
		{"--from-dir=/tmp", "--compare=текст", "--dry-run"},
		{"--from-dir=/tmp", "--compare=текст", "--dry-run=false"},
		{"--from-dir=/tmp", "--compare=текст", "--from-dir=/tmp"},
	} {
		var out, diag bytes.Buffer
		if code := run(t.Context(), args, &out, &diag); code != 2 || out.Len() != 0 || diag.Len() == 0 {
			t.Fatal(args, code, out.String(), diag.String())
		}
	}
}

func TestCompareRequiresReadOnlyStand(t *testing.T) {
	t.Setenv("PGUSER", "afterlink")
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "copy")
	if err := store.Init(t.Context(), dir); err != nil {
		t.Fatal(err)
	}
	var out, diag bytes.Buffer
	args := []string{"--from-dir", dir, "--compare=запрос", "--compare=другой"}
	if code := run(t.Context(), args, &out, &diag); code != 1 || out.Len() != 0 || !strings.Contains(diag.String(), pgconfig.ErrSettings.Error()) || strings.Contains(diag.String(), "запрос") {
		t.Fatal(code, out.String(), diag.String())
	}
}

func TestComposeMigrationRequiresExplicitInstallationAndSpace(t *testing.T) {
	for key, value := range map[string]string{
		"AFTERLINK_INSTALLATION": "", "AFTERLINK_TARGET_BYTES": "1",
		"PGDATABASE": "afterlink_test", "PGHOST": "127.0.0.1", "PGPORT": "15432",
		"PGUSER": "afterlink", "PGPASSWORD": "synthetic", "PGSERVICE": "",
		"S3_BUCKET": "afterlink-test", "AWS_ENDPOINT_URL_S3": "http://127.0.0.1:19000", "AWS_REGION": "us-east-1",
		"AWS_ACCESS_KEY_ID": "synthetic", "AWS_SECRET_ACCESS_KEY": "synthetic",
	} {
		t.Setenv(key, value)
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "private-source")
	if err := store.Init(t.Context(), dir); err != nil {
		t.Fatal(err)
	}
	check := func(want string, flags ...string) {
		t.Helper()
		var out, diag bytes.Buffer
		args := append([]string{"--from-dir", dir}, flags...)
		if code := run(t.Context(), args, &out, &diag); code != 1 || out.Len() != 0 || !strings.Contains(diag.String(), want) || strings.Contains(diag.String(), dir) {
			t.Fatal(code, out.String(), diag.String())
		}
	}
	check(pgconfig.ErrSettings.Error())
	t.Setenv("AFTERLINK_INSTALLATION", "compose")
	check("места")
	check("места", "--dry-run")
	check(pgconfig.ErrSettings.Error(), "--compare=запрос")
	t.Setenv("AFTERLINK_INSTALLATION", "")
	t.Setenv("AWS_REGION", "")
	check("client.env", "--dry-run")
}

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
