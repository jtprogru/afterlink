//go:build slice

package backup

import (
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jtprogru/afterlink/internal/pgconfig"
	"github.com/jtprogru/afterlink/internal/postgres"
)

func TestUpgradeSchema(t *testing.T) {
	ctx := t.Context()
	cfg, bucket, err := pgconfig.Config("afterlink", true)
	if err != nil || cfg.Database != "afterlink_slice" {
		t.Fatal("нужен одноразовый стенд", err)
	}
	c, err := offline(ctx, cfg)
	must(t, err)
	defer func() { must(t, c.Close(ctx)) }()
	must(t, postgres.CheckUnused(ctx, c, bucket))
	id := strings.Repeat("a", 32)
	for _, tc := range []struct {
		name, library string
		schema        int
		ready, column bool
	}{
		{"wrong installation", strings.Repeat("b", 32), 10, true, false},
		{"wrong schema", id, 11, true, false},
		{"not ready", id, 10, false, false},
		{"failed DDL", id, 10, true, true},
		{"upgrade", id, 10, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Внешняя транзакция убирает только синтетические данные этого сценария.
			tx, err := c.Begin(ctx)
			must(t, err)
			defer func() { must(t, tx.Rollback(ctx)) }()
			_, err = tx.Exec(ctx, `CREATE TABLE public.library_meta (singleton boolean, instance_id text, schema_version integer, ready boolean);
				CREATE TABLE public.feed_keys (feed_id bigint, identity_digest text);
				CREATE TABLE public.discoveries (discovery_id bigint);
				INSERT INTO public.discoveries VALUES (42)`)
			must(t, err)
			_, err = tx.Exec(ctx, `INSERT INTO public.library_meta VALUES (true,$1,$2,$3)`, tc.library, tc.schema, tc.ready)
			must(t, err)
			if tc.column {
				_, err = tx.Exec(ctx, `ALTER TABLE public.discoveries ADD COLUMN origin_removed boolean DEFAULT true`)
				must(t, err)
			}
			err = pgx.BeginFunc(ctx, tx, func(sub pgx.Tx) error { return upgradeSchema(ctx, sub, id) })
			wantSchema := tc.schema
			if tc.name == "upgrade" {
				must(t, err)
				wantSchema = 11
				var removed, indexed bool
				must(t, tx.QueryRow(ctx, `SELECT origin_removed, to_regclass('public.keys_by_feed_identity') IS NOT NULL
					FROM public.discoveries WHERE discovery_id=42`).Scan(&removed, &indexed))
				if removed || !indexed {
					t.Fatal("неверный флаг или нет индекса ключей", removed, indexed)
				}
			} else if err == nil {
				t.Fatal("принята несовместимая база")
			}
			var valid bool
			must(t, tx.QueryRow(ctx, `SELECT instance_id=$1 AND schema_version=$2 AND ready=$3 FROM public.library_meta`, tc.library, wantSchema, tc.ready).Scan(&valid))
			if !valid {
				t.Fatal("неверные метаданные после перехода или отката")
			}
		})
	}
	must(t, postgres.CheckUnused(ctx, c, bucket))
}
