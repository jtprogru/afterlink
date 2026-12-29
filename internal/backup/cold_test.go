package backup

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jtprogru/afterlink/internal/postgres"
)

func TestOfflineFailure(t *testing.T) {
	t.Setenv("PGSERVICE", "")
	cfg, err := pgx.ParseConfig("host=127.0.0.1 port=34561 user=test dbname=synthetic password=mock sslmode=disable")
	must(t, err)
	calls := 0
	cfg.DialFunc = func(_ context.Context, network, addr string) (net.Conn, error) {
		calls++
		if network != "tcp" || addr != "127.0.0.1:34561" {
			t.Fatal(network, addr)
		}
		return nil, errors.New("private-driver")
	}
	dir := filepath.Join(privateDir(t), "copy")
	if _, err := Capture(t.Context(), dir, "test", cfg, nil); !errors.Is(err, errOffline) || calls != 1 || strings.Contains(Diagnostic(err), "private") {
		t.Fatal(calls, err)
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("после отказа подключения создан каталог", err)
	}
	if _, _, err := Restore(t.Context(), dir, cfg, nil); !errors.Is(err, errInvalid) || calls != 1 {
		t.Fatal("подключение до проверки комплекта", calls, err)
	}
	must(t, Create(t.Context(), dir, func(f *Files) (Manifest, error) { return sample(t, f, true), nil }))
	if _, timing, err := Restore(t.Context(), dir, cfg, nil); !errors.Is(err, errOffline) || timing != (Timing{}) || calls != 2 {
		t.Fatal("ошибка открытия при восстановлении", calls, timing, err)
	}
}

func TestDumpCommands(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	cfg := new(pgx.ConnConfig)
	cfg.Database = "synthetic"
	for _, tc := range []struct {
		fail  string
		calls int
		want  error
	}{
		{"pg_dump", 1, errDump}, {"pg_restore", 2, errDump}, {"none", 2, nil},
	} {
		t.Run(tc.fail, func(t *testing.T) {
			dir := filepath.Join(privateDir(t), "copy")
			calls := 0
			run := func(cmd *exec.Cmd) error {
				calls++
				switch calls {
				case 1:
					if !slices.Equal(cmd.Args, []string{"pg_dump", "--no-password", "--format=custom", "--exclude-table-data=public.search_documents", "--exclude-table-data=public.search_parts", "--dbname=synthetic"}) || cmd.Stdin != nil {
						t.Fatal(cmd.Args)
					}
					must(t, text("dump")(cmd.Stdout))
				case 2:
					if !slices.Equal(cmd.Args, []string{"pg_restore", "--no-password", "--format=custom", "--file=-", "--no-owner", "--no-acl"}) || cmd.Stdout != io.Discard {
						t.Fatal(cmd.Args)
					}
					data, err := io.ReadAll(cmd.Stdin)
					if err != nil || string(data) != "dump" {
						t.Fatal(string(data), err)
					}
				default:
					t.Fatal("лишняя команда", cmd.Args)
				}
				if tc.fail == cmd.Args[0] {
					return errors.New("private-dump")
				}
				return nil
			}
			err := Create(t.Context(), dir, func(f *Files) (Manifest, error) {
				sum, err := f.captureDump(t.Context(), cfg, run)
				if err != nil {
					return Manifest{}, err
				}
				if sum != fmt.Sprintf("%x", sha256.Sum256([]byte("dump"))) {
					t.Fatal("неверная сумма дампа", sum)
				}
				must(t, f.Write("feeds.json", text("{}")))
				must(t, f.Write("articles.txt", text("")))
				return Manifest{Library: strings.Repeat("a", 32), Schema: postgres.SchemaVersion, Build: "test", Created: time.Now().UTC(), DumpSHA256: sum}, nil
			})
			if !errors.Is(err, tc.want) || calls != tc.calls || strings.Contains(Diagnostic(err), "private") {
				t.Fatal(calls, err)
			}
			if tc.want == nil {
				_, err := Verify(t.Context(), dir)
				must(t, err)
			} else if _, err := os.Lstat(filepath.Join(dir, manifestName)); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("опубликован неполный комплект", err)
			}
		})
	}
}

func TestRestoreCommandFailure(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	cfg := new(pgx.ConnConfig)
	cfg.Database = "synthetic"
	dump := strings.NewReader("dump")
	calls := 0
	err := restoreDump(t.Context(), cfg, dump, func(cmd *exec.Cmd) error {
		calls++
		if !slices.Equal(cmd.Args, []string{"pg_restore", "--no-password", "--format=custom", "--exit-on-error", "--no-owner", "--no-acl", "--single-transaction", "--dbname=synthetic"}) || cmd.Stdin != dump || cmd.Stdout != io.Discard || cmd.Stderr != io.Discard {
			t.Fatal(cmd.Args)
		}
		return errors.New("private-restore")
	})
	if !errors.Is(err, errRestore) || calls != 1 || strings.Contains(Diagnostic(err), "private") {
		t.Fatal(calls, err)
	}
}

func TestPostgresToolEnvironment(t *testing.T) {
	t.Setenv("PGHOSTADDR", "unwanted")
	t.Setenv("PGOPTIONS", "unwanted")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "unwanted")
	cfg := new(pgx.ConnConfig)
	cfg.Host, cfg.Port, cfg.Password = "127.0.0.1", 12345, "synthetic-secret"
	for _, name := range []string{"pg_dump", "pg_restore"} {
		cmd := pgTool(t.Context(), cfg, name, "--format=custom")
		env := strings.Join(cmd.Env, "\n")
		if strings.Contains(env, "unwanted") || !strings.Contains(env, "PGPORT=12345\n") || !strings.Contains(env, "PGPASSWORD=synthetic-secret\n") || strings.Contains(strings.Join(cmd.Args, " "), cfg.Password) {
			t.Fatal("реквизиты или адрес переданы неверно")
		}
	}
}
