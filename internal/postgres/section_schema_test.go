//go:build slice

package postgres

import (
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestSectionSchema(t *testing.T) {
	ctx := t.Context()
	c := connectSlice(t, ctx)
	for _, scenario := range []string{"empty", "history", "rollback"} {
		t.Run(scenario, func(t *testing.T) {
			tx, err := c.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			exec := func(sql string) {
				t.Helper()
				if _, err := tx.Exec(ctx, sql); err != nil {
					t.Fatal(err)
				}
			}
			check := func(sql string) {
				t.Helper()
				var ok bool
				if err := tx.QueryRow(ctx, sql).Scan(&ok); err != nil || !ok {
					t.Fatal(sql, err)
				}
			}
			exec(schema11)
			if scenario != "empty" {
				exec(`SELECT setval('public.feeds_feed_id_seq',100,true);
					INSERT INTO public.feeds(feed_id,name,host,url_digest,url,state,revision,enabled_at,baseline_at,interval_minutes,etag)
					VALUES (42,'Лента','example.org',repeat('a',64),'https://example.org/rss','active',7,100,200,60,'v1'),
					(73,'Архив','example.org',repeat('b',64),NULL,'retired',8,NULL,NULL,30,NULL);
					INSERT INTO public.feed_seen VALUES (42,repeat('c',64),200,300),(42,repeat('d',64),200,200);
					INSERT INTO public.feed_keys VALUES (42,repeat('e',64),repeat('c',64));
					INSERT INTO public.discoveries(identity,identity_digest,url,first_seen_at,last_seen_at,decision,reaction)
					VALUES ('item',encode(sha256(convert_to('item','UTF8')),'hex'),'https://example.org/a',200,300,'skipped','like');
					INSERT INTO public.discovery_origins VALUES (1,42,200,300)`)
			}
			if scenario == "rollback" {
				exec(`CREATE TABLE public.subscription_seen (conflict int)`)
			}
			err = pgx.BeginFunc(ctx, tx, func(sub pgx.Tx) error {
				_, err := sub.Exec(ctx, SectionSchema)
				return err
			})
			if scenario == "rollback" {
				if err == nil {
					t.Fatal("принят конфликт таблиц")
				}
				check(`SELECT to_regclass('public.subscriptions') IS NULL AND state='active' AND baseline_at=200 FROM public.feeds WHERE feed_id=42`)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			check(`SELECT NOT EXISTS (SELECT FROM public.sources)`)
			if scenario == "empty" {
				check(`SELECT NOT EXISTS (SELECT FROM public.subscriptions)`)
				return
			}
			check(`SELECT s.source_id IS NULL AND s.subscription_id=42 AND s.name='Лента' AND s.state='active'
				AND s.revision=7 AND s.enabled_at=100 AND s.baseline_at=200 AND f.interval_minutes=60 AND f.etag='v1'
				FROM public.subscriptions s JOIN public.feeds f USING(feed_id) WHERE feed_id=42`)
			check(`SELECT state='retired' AND url IS NULL FROM public.subscriptions JOIN public.feeds USING(feed_id) WHERE feed_id=73`)
			check(`SELECT count(*)=2 AND bool_and((ss.first_seen_at,ss.last_seen_at) IS NOT DISTINCT FROM (fs.first_seen_at,fs.last_seen_at))
				FROM public.subscription_seen ss JOIN public.feed_seen fs USING(feed_id,identity_digest) WHERE subscription_id=42`)
			check(`SELECT k.item_key_digest=repeat('e',64) AND s.first_seen_at=200 AND s.last_seen_at=300
				FROM public.feed_seen s JOIN public.feed_keys k USING(feed_id,identity_digest) WHERE feed_id=42`)
			check(`SELECT subscription_id=42 AND feed_id=42 AND o.first_seen_at=200 AND o.last_seen_at=300 AND decision='skipped' AND reaction='like'
				FROM public.discovery_origins o JOIN public.discoveries USING(discovery_id) WHERE discovery_id=1`)
			exec(`INSERT INTO public.sources(name,home_url,host,path_prefix) VALUES ('Team','https://example.org/team/','example.org','/team/');
				INSERT INTO public.subscriptions(feed_id,source_id) VALUES (42,1)`)
			check(`SELECT subscription_id=101 AND state='paused' AND baseline_at IS NULL AND NOT EXISTS
				(SELECT FROM public.subscription_seen ss WHERE ss.subscription_id=s.subscription_id) FROM public.subscriptions s WHERE source_id=1`)
			exec(`INSERT INTO public.discovery_origins(discovery_id,subscription_id,feed_id,first_seen_at,last_seen_at)
				SELECT 1,subscription_id,feed_id,400,400 FROM public.subscriptions WHERE source_id=1`)
			check(`SELECT count(*)=2 FROM public.discovery_origins WHERE discovery_id=1 AND feed_id=42`)
			check(`WITH duplicate AS (INSERT INTO public.subscriptions(feed_id) VALUES (42) ON CONFLICT DO NOTHING RETURNING 1)
				SELECT NOT EXISTS (SELECT FROM duplicate)`)
		})
	}
}
