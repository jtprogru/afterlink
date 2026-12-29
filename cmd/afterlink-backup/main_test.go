package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jtprogru/afterlink/internal/backup"
	"github.com/jtprogru/afterlink/internal/postgres"
)

func TestBackupCommands(t *testing.T) {
	for k, v := range map[string]string{
		"AFTERLINK_INSTALLATION": "", "PGSERVICE": "", "PGDATABASE": "afterlink_slice", "PGHOST": "127.0.0.1", "PGPORT": "34561",
		"PGUSER": "afterlink", "PGPASSWORD": "private-password", "S3_BUCKET": "afterlink-slice", "AWS_ENDPOINT_URL_S3": "http://127.0.0.1:34562",
		"AWS_ACCESS_KEY_ID": "synthetic", "AWS_SECRET_ACCESS_KEY": "synthetic",
	} {
		t.Setenv(k, v)
	}
	for _, action := range []string{"create", "restore", "upgrade"} {
		for _, outcome := range []string{"success", "error", "incomplete"} {
			if action == "create" && outcome == "incomplete" {
				continue
			}
			t.Run(action+"/"+outcome, func(t *testing.T) {
				dir := filepath.Join(t.TempDir(), "private-copy")
				schema := postgres.SchemaVersion
				if action == "upgrade" {
					schema = 11
				}
				m := backup.Manifest{Schema: schema, Snapshots: 3, Unfinished: 1, Stats: postgres.ArchiveStats{Objects: 5, Bytes: 42, NotUploaded: 2}}
				var failure error
				if outcome != "success" {
					failure = errors.New("private-driver")
				}
				calls := 0
				check := func(ctx context.Context, path string, cfg *pgx.ConnConfig, b postgres.Objects, readOnly string) {
					calls++
					if ctx != t.Context() || path != dir || b == nil || cfg.Database != "afterlink_slice" || cfg.RuntimeParams["default_transaction_read_only"] != readOnly {
						t.Fatal("параметры операции")
					}
				}
				var ops operations
				if action == "create" {
					ops.capture = func(ctx context.Context, path, build string, cfg *pgx.ConnConfig, b postgres.Objects) (backup.Manifest, error) {
						check(ctx, path, cfg, b, "on")
						if build != version {
							t.Fatal(build)
						}
						return m, failure
					}
				} else {
					restore := func(ctx context.Context, path string, cfg *pgx.ConnConfig, b postgres.Objects) (backup.Manifest, backup.Timing, error) {
						check(ctx, path, cfg, b, "off")
						if outcome == "error" {
							return m, backup.Timing{}, failure
						}
						return m, backup.Timing{Archive: time.Second, Index: 2 * time.Second}, failure
					}
					if action == "restore" {
						ops.restore = restore
					} else {
						ops.upgrade = restore
					}
				}
				var out, diag bytes.Buffer
				code := ops.run(t.Context(), []string{action, "--dir", dir, "--offline"}, &out, &diag)
				if calls != 1 || strings.Contains(out.String()+diag.String(), "private-") {
					t.Fatal("лишний вызов или утечка", calls)
				}
				if failure != nil {
					if code != 1 || out.Len() != 0 || diag.Len() == 0 || strings.Contains(diag.String(), "поиск неполный") != (outcome == "incomplete") {
						t.Fatal(code, out.String(), diag.String())
					}
					return
				}
				want := fmt.Sprintf("%s: schema=%d snapshots=3 unfinished=1 objects=5 bytes=42 reserved=2", action, schema)
				if action == "upgrade" {
					want += fmt.Sprintf(" target_schema=%d", postgres.SchemaVersion)
				}
				if action != "create" {
					want += " archive=1s index=2s"
				}
				if code != 0 || diag.Len() != 0 || out.String() != want+"\n" {
					t.Fatal(code, out.String(), diag.String())
				}
			})
		}
	}
}

func TestArguments(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "private-copy")
	t.Setenv("AFTERLINK_INSTALLATION", "")
	t.Setenv("PGDATABASE", "afterlink_test")
	t.Setenv("PGPASSWORD", "private-password")
	for _, tc := range []struct {
		args []string
		code int
	}{
		{nil, 2}, {[]string{"--help"}, 0}, {[]string{"create", dir}, 2}, {[]string{"create", "--dir", dir}, 2},
		{[]string{"restore", "--dir", dir}, 2}, {[]string{"verify", "--dir", "relative"}, 2},
		{[]string{"verify", "--dir", dir, "--offline"}, 2}, {[]string{"restore", "--dir", "/", "--offline"}, 2},
		{[]string{"verify", "--dir", dir}, 1}, {[]string{"create", "--dir", dir, "--offline"}, 1}, {[]string{"restore", "--dir", dir, "--offline"}, 1},
		{[]string{"verify-legacy", "--dir", dir}, 1}, {[]string{"verify-legacy", "--dir", dir, "--offline"}, 2},
		{[]string{"upgrade", "--dir", dir}, 2}, {[]string{"upgrade", "--dir", dir, "--offline"}, 1},
		{[]string{"upgrade", "--dir", "relative", "--offline"}, 2}, {[]string{"upgrade", "--dir", dir, "--force"}, 2},
	} {
		var out bytes.Buffer
		if code := run(t.Context(), tc.args, &out, &out); code != tc.code || strings.Contains(out.String(), "private-") {
			t.Fatalf("код %d, ожидался %d; длина ответа %d", code, tc.code, out.Len())
		}
	}
}
