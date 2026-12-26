package backup

import (
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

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
