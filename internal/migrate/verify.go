package migrate

import (
	"cmp"
	"context"
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jtprogru/afterlink/internal/store"
)

// Сверяем с планом исходной копии, а не с другими таблицами цели: при
// согласованной подмене ID внешние ключи и число строк останутся верными.
func (p *Plan) verifyRows(ctx context.Context, tx pgx.Tx) error {
	// В SQLite ключи идут по исходной строке; в PostgreSQL остаётся только отпечаток.
	keys := slices.Clone(p.feeds.keys)
	slices.SortFunc(keys, func(a, b []any) int {
		return cmp.Or(cmp.Compare(a[0].(int64), b[0].(int64)), cmp.Compare(a[1].(string), b[1].(string)))
	})
	revision := make(map[int64]int64)
	for _, s := range p.snapshots {
		if s.md != 0 {
			revision[s.id] = 1
		}
	}
	for _, check := range []struct {
		query string
		count int
		want  func(int) []any
	}{
		// При импорте на текущий Markdown приходится ровно одно подтверждённое событие.
		{`SELECT a.id,a.seq,a.origin,coalesce(a.current_snapshot_id,0),a.revision,coalesce(o.revision,0),
			o.article_id IS NULL OR (o.snapshot_id=a.current_snapshot_id AND o.delivered_at IS NOT NULL AND o.token IS NULL AND o.lease_until IS NULL AND o.attempts=0)
			FROM public.articles a LEFT JOIN public.outbox o ON o.article_id=a.id ORDER BY a.seq`, len(p.articles), func(i int) []any {
			a := p.articles[i]
			return []any{string(a.id), a.seq, a.origin, a.current, revision[a.current], revision[a.current], true}
		}},
		{`SELECT id,article_id,html_id,coalesce(md_id,0),operation_id FROM public.snapshots ORDER BY id`, len(p.snapshots), func(i int) []any {
			s := p.snapshots[i]
			return []any{s.id, string(s.article), s.html, s.md, fmt.Sprintf("legacy:%d", s.job)}
		}},
		{`SELECT id,article_id,kind,object_key,size,sha256,coalesce(html_origin,''),coalesce(archived_mime,'') FROM public.artifacts ORDER BY id`, len(p.objects), func(i int) []any {
			a := p.objects[i]
			return []any{a.ID, string(a.ArticleID), a.Kind, a.Key, a.Size, a.SHA256, a.HTMLOrigin, p.archivedMIME[a.ID]}
		}},
		{`SELECT img_id,operation_id,url_hash,mime FROM public.images ORDER BY img_id`, len(p.images), func(i int) []any {
			im := p.images[i]
			return []any{im.img, p.jobs.htmlOwners[im.html], im.hash, im.mime}
		}},
		{`SELECT job_no,operation_id,article_id,batch_id,coalesce(expected_snapshot_id,0),coalesce(checkpoint_id,0),
			legacy_operation,legacy_stage,legacy_error,legacy_warning,legacy_source_failure,legacy_updated_at,
			attempts::bigint,next_at,redirect_url,redirect_hops::bigint,cancelled,coalesce(failure,''),finished_at IS NOT NULL,
			coalesce(html_source,''),coalesce(html_key,''),coalesce(md_key,''),legacy_html,images_only,rebuild,
			metadata,token IS NULL AND lease_until IS NULL AND NOT superseded FROM public.jobs ORDER BY job_no`, len(p.jobs.jobs), func(i int) []any {
			j := p.jobs.jobs[i]
			return []any{j.id, j.operationID(), string(j.article), j.batch, j.expected, j.checkpoint,
				j.operation, j.stage, j.message, j.warning, j.sourceFailure, j.updated,
				j.attempts, j.next, j.redirect, j.hops, j.state == "cancelled", j.failure, j.finished != nil,
				j.htmlSource, j.html.Key, j.md.Key, j.html.ID != 0, j.operation == "images", j.operation == "rebuild", json.RawMessage(j.metadata), true}
		}},
		{`SELECT id,kind,state,created_at FROM public.batches ORDER BY id`, len(p.jobs.groups), func(i int) []any {
			g := p.jobs.groups[i]
			return []any{g.ID, g.Kind, g.State, g.CreatedAt}
		}},
		{`SELECT id,period,zone,cap,boundary,cursor,next_at,enabled FROM public.schedules ORDER BY id`, len(p.jobs.schedules), func(i int) []any {
			s := p.jobs.schedules[i]
			return []any{s.ID, s.Period, s.Zone, s.Cap, s.Boundary, s.Cursor, s.NextAt, s.enabled}
		}},
		{`SELECT schedule_id,scheduled_at,run_at,reason,batch_id,first_seq,last_seq FROM public.timer_runs ORDER BY schedule_id,scheduled_at`, len(p.jobs.runs), func(i int) []any {
			r := p.jobs.runs[i]
			return []any{r.schedule, r.scheduled, r.ran, r.reason, r.batch, r.first, r.last}
		}},
		{`SELECT key,until,reason FROM public.http_limits ORDER BY key COLLATE "C"`, len(p.jobs.limits), func(i int) []any {
			h := p.jobs.limits[i]
			return []any{h.key, h.until, h.reason}
		}},
		{`SELECT source_id FROM public.sources LIMIT 1`, 0, nil},
		{`SELECT feed_id,host,url_digest,url,interval_minutes::bigint,format,revision,last_attempt_at,last_success_at,
			next_poll_at,retry_at,attempts::bigint,error_count::bigint,error_code,blocked_reason,etag,last_modified,summary,
			lease_token,lease_until FROM public.feeds ORDER BY feed_id`, len(p.feeds.feeds), func(i int) []any {
			return append(slices.Clip(p.feeds.feeds[i]), nil, nil)
		}},
		{`SELECT subscription_id,feed_id,source_id,name,state,revision,enabled_at,baseline_at FROM public.subscriptions ORDER BY subscription_id`, len(p.feeds.subscriptions), func(i int) []any {
			return p.feeds.subscriptions[i]
		}},
		{`SELECT feed_id,identity_digest,first_seen_at,last_seen_at FROM public.feed_seen ORDER BY feed_id,identity_digest COLLATE "C"`, len(p.feeds.seen), func(i int) []any {
			return append(slices.Clip(p.feeds.seen[i]), nil, nil)
		}},
		{`SELECT subscription_id,feed_id,identity_digest FROM public.subscription_seen ORDER BY subscription_id,identity_digest COLLATE "C"`, len(p.feeds.seen), func(i int) []any {
			seen := p.feeds.seen[i]
			return []any{seen[0], seen[0], seen[1]}
		}},
		{`SELECT feed_id,item_key_digest,identity_digest FROM public.feed_keys ORDER BY feed_id,item_key_digest COLLATE "C"`, len(keys), func(i int) []any {
			return keys[i]
		}},
		{`SELECT discovery_id,identity,identity_digest,url,title,author,published_at,first_seen_at,last_seen_at,decision,article_id FROM public.discoveries ORDER BY discovery_id`, len(p.feeds.finds), func(i int) []any {
			return p.feeds.finds[i]
		}},
		{`SELECT discovery_id,subscription_id,feed_id,first_seen_at,last_seen_at FROM public.discovery_origins ORDER BY discovery_id,subscription_id`, len(p.feeds.links), func(i int) []any {
			return p.feeds.links[i]
		}},
	} {
		rows, err := tx.Query(ctx, check.query)
		if err != nil {
			return err
		}
		i := 0
		for rows.Next() {
			got, err := rows.Values()
			if err != nil || i >= check.count || !slices.EqualFunc(got, check.want(i), sameValue) {
				rows.Close()
				return store.ErrConflict
			}
			i++
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if i != check.count {
			return store.ErrConflict
		}
	}
	return nil
}

func sameValue(got, want any) bool {
	// pgx декодирует jsonb; порядок полей и пробелы SQLite не значимы.
	if raw, ok := want.(json.RawMessage); ok {
		if len(raw) == 0 {
			return got == nil
		}
		var expected any
		return json.Unmarshal(raw, &expected) == nil && reflect.DeepEqual(got, expected)
	}
	// Разворачиваем указатели и sql.NullString из SQLite в скалярные значения.
	v, err := driver.DefaultParameterConverter.ConvertValue(want)
	return err == nil && got == v
}
