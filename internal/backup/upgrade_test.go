//go:build slice

package backup

import (
	"errors"
	"io"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jtprogru/afterlink/internal/pgconfig"
	"github.com/jtprogru/afterlink/internal/postgres"
)

func legacyTables(t *testing.T) string {
	t.Helper()
	var ddl strings.Builder
	for _, name := range []string{"schema", "outbox", "http", "images", "schedule", "feeds", "inbox"} {
		sql, err := os.ReadFile("../postgres/" + name + ".sql")
		must(t, err)
		ddl.Write(sql)
	}
	return ddl.String()
}

// Сценарий storage-backup восстанавливает этот комплект на другой одноразовой паре.
func TestLegacyDump(t *testing.T) {
	ctx := t.Context()
	dir := os.Getenv("AFTERLINK_LEGACY_DUMP")
	version, err := strconv.Atoi(os.Getenv("AFTERLINK_LEGACY_SCHEMA"))
	if err != nil || !legacySchema(version) || dir == "" {
		t.Fatal("нужен сценарий storage-backup")
	}
	cfg, bucket, err := pgconfig.Config("afterlink", true)
	if err != nil || cfg.Database != "afterlink_slice" {
		t.Fatal("нужен одноразовый стенд", err)
	}
	c, err := offline(ctx, cfg)
	must(t, err)
	defer func() { must(t, c.Close(ctx)) }()
	must(t, postgres.CheckUnused(ctx, c, bucket))
	ddl := legacyTables(t)
	if version == 11 {
		ddl += postgres.FeedOriginsSchema
	}
	_, err = c.Exec(ctx, ddl+`INSERT INTO public.feeds(name,host,url_digest,state) VALUES ('Архив','example.org',repeat('a',64),'retired');
		INSERT INTO public.feed_seen VALUES (1,repeat('c',64),100,200);
		INSERT INTO public.discoveries(identity,identity_digest,url,first_seen_at,last_seen_at)
		VALUES ('item',encode(sha256(convert_to('item','UTF8')),'hex'),'https://example.org/a',100,200);
		INSERT INTO public.discovery_origins VALUES (1,1,100,200)`)
	must(t, err)
	id := strings.Repeat("a", 32)
	_, err = c.Exec(ctx, `INSERT INTO public.library_meta(instance_id,schema_version) VALUES ($1,$2)`, id, version)
	must(t, err)
	const exported = `{"version":2,"feeds":[],"retired":[{"id":1,"name":"Архив","host":"example.org","interval_minutes":30,"format":null,"state":"retired","blocked":false}]}` + "\n"
	must(t, Create(ctx, dir, func(f *Files) (Manifest, error) {
		must(t, f.Write("postgres.dump", func(w io.Writer) error {
			cmd := pgTool(ctx, cfg, "pg_dump", "--format=custom", "--dbname="+cfg.Database)
			cmd.Stdout = w
			return cmd.Run()
		}))
		must(t, f.Write("articles.txt", text("")))
		must(t, f.Write("feeds.json", text(exported)))
		return Manifest{Library: id, Schema: postgres.SchemaVersion, Build: "fixture", Created: time.Now().UTC()}, nil
	}))
	m, err := Verify(ctx, dir)
	must(t, err)
	m.Schema = version
	rewriteManifest(t, dir, m)
}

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
	// Исходные таблицы схемы 10, без расширения оценок.
	schema10 := legacyTables(t)
	id := strings.Repeat("a", 32)
	for _, tc := range []struct {
		name, library      string
		dump, manifest     int
		ready              bool
		conflict, wantCode string
	}{
		{"wrong installation", strings.Repeat("b", 32), 10, 10, true, "", "binding"},
		{"dump 11 manifest 10", id, 11, 10, true, "", "binding"},
		{"dump 10 manifest 11", id, 10, 11, true, "", "binding"},
		{"not legacy", id, 11, 12, true, "", "binding"},
		{"not ready", id, 11, 11, false, "", "binding"},
		{"failed 10 to 11", id, 10, 10, true, `ALTER TABLE public.discoveries ADD COLUMN origin_removed boolean`, "42701"},
		{"rollback both steps", id, 10, 10, true, `CREATE TABLE public.subscription_seen (conflict int)`, "42P07"},
		{"rollback 11 to 12", id, 11, 11, true, `CREATE TABLE public.subscription_seen (conflict int)`, "42P07"},
		{"upgrade 10", id, 10, 10, true, "", ""},
		{"upgrade 11", id, 11, 11, true, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Внешняя транзакция убирает только синтетические данные этого сценария.
			tx, err := c.Begin(ctx)
			must(t, err)
			defer func() { must(t, tx.Rollback(ctx)) }()
			exec := func(sql string, args ...any) {
				t.Helper()
				_, err := tx.Exec(ctx, sql, args...)
				must(t, err)
			}
			check := func(sql string, args ...any) {
				t.Helper()
				var ok bool
				must(t, tx.QueryRow(ctx, sql, args...).Scan(&ok))
				if !ok {
					t.Fatal(sql)
				}
			}
			exec(schema10)
			if tc.dump == 11 {
				exec(postgres.FeedOriginsSchema)
			}
			exec(`INSERT INTO public.library_meta(instance_id,schema_version,ready) VALUES ($1,$2,$3)`, tc.library, tc.dump, tc.ready)
			exec(`INSERT INTO public.feeds(feed_id,name,host,url_digest,state) VALUES (42,'Архив','example.org',repeat('a',64),'retired');
				INSERT INTO public.discoveries(identity,identity_digest,url,first_seen_at,last_seen_at)
				VALUES ('item',encode(sha256(convert_to('item','UTF8')),'hex'),'https://example.org/a',100,200);
				INSERT INTO public.discovery_origins VALUES (1,42,100,200)`)
			if tc.conflict != "" {
				exec(tc.conflict)
			}
			m := Manifest{Library: id, Schema: tc.manifest}
			err = pgx.BeginFunc(ctx, tx, func(sub pgx.Tx) error { return upgradeSchema(ctx, sub, m) })
			wantSchema := tc.dump
			switch tc.wantCode {
			case "":
				must(t, err)
				wantSchema = 12
				check(`SELECT NOT origin_removed AND s.subscription_id=42 AND s.source_id IS NULL AND s.state='retired' AND s.name='Архив'
					FROM public.discoveries JOIN public.discovery_origins USING(discovery_id)
					JOIN public.subscriptions s USING(subscription_id,feed_id) WHERE discovery_id=1`)
			case "binding":
				if !errors.Is(err, postgres.ErrBinding) {
					t.Fatal("ожидался отказ до DDL", err)
				}
			default:
				var pgErr *pgconn.PgError
				if !errors.As(err, &pgErr) || pgErr.Code != tc.wantCode {
					t.Fatal("ожидался конфликт DDL", tc.wantCode, err)
				}
			}
			if err != nil {
				check(`SELECT to_regclass('public.subscriptions') IS NULL AND state='retired' FROM public.feeds WHERE feed_id=42`)
			}
			check(`SELECT instance_id=$1 AND schema_version=$2 AND ready=$3 FROM public.library_meta`, tc.library, wantSchema, tc.ready)
			check(`SELECT (to_regclass('public.keys_by_feed_identity') IS NOT NULL)=$1`, wantSchema >= 11)
		})
	}
	must(t, postgres.CheckUnused(ctx, c, bucket))
}
