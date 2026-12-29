package main

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jtprogru/afterlink/internal/migrate"
	"github.com/jtprogru/afterlink/internal/pgconfig"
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
		if code := runWith(t.Context(), args, &out, &diag, func(context.Context, string) (*migrate.Plan, error) {
			t.Fatal("проверка копии при неверных аргументах")
			return nil, nil
		}); code != 2 || out.Len() != 0 || diag.Len() == 0 {
			t.Fatal(args, code, out.String(), diag.String())
		}
	}
}

func checkRejection(t *testing.T, prepareErr error, want string, flags ...string) {
	t.Helper()
	const dir = "/private-source"
	calls := 0
	prepare := func(ctx context.Context, path string) (*migrate.Plan, error) {
		calls++
		if ctx != t.Context() || path != dir {
			t.Fatal("неверный источник", path)
		}
		if prepareErr != nil {
			return nil, prepareErr
		}
		return &migrate.Plan{RequiredBytes: 2}, nil
	}
	var out, diag bytes.Buffer
	args := append([]string{"--from-dir", dir}, flags...)
	code := runWith(t.Context(), args, &out, &diag, prepare)
	if calls != 1 || code != 1 || out.Len() != 0 || !strings.Contains(diag.String(), want) || strings.Contains(diag.String(), dir) || strings.Contains(diag.String(), "запрос") {
		t.Fatal(calls, code, out.String(), diag.String())
	}
}

func TestCompareRequiresReadOnlyStand(t *testing.T) {
	t.Setenv("PGUSER", "afterlink")
	checkRejection(t, nil, pgconfig.ErrSettings.Error(), "--compare=запрос", "--compare=другой")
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
	checkRejection(t, nil, pgconfig.ErrSettings.Error())
	t.Setenv("AFTERLINK_INSTALLATION", "compose")
	checkRejection(t, nil, "места")
	checkRejection(t, nil, "места", "--dry-run")
	checkRejection(t, nil, pgconfig.ErrSettings.Error(), "--compare=запрос")
	t.Setenv("AFTERLINK_INSTALLATION", "")
	t.Setenv("AWS_REGION", "")
	checkRejection(t, nil, "client.env", "--dry-run")
}

func TestPrepareFailureBeforeTarget(t *testing.T) {
	t.Setenv("PGHOST", "private-host.invalid")
	failure := errors.New("неизвестный формат исходной копии")
	checkRejection(t, failure, failure.Error(), "--dry-run")
	checkRejection(t, failure, failure.Error(), "--compare=запрос")
	checkRejection(t, failure, failure.Error())
}
