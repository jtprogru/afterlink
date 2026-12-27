package migrate

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jtprogru/afterlink/internal/archive"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

type jobPlan struct {
	count, batches, unfinished int64
	htmlOwners                 map[int64]string
	jobs                       []legacyJob
	groups                     []store.Batch
	schedules                  []legacySchedule
	runs                       []legacyRun
	limits                     []legacyLimit
}

type legacyJob struct {
	id, batch, created, updated, next, checkpoint, expected          int64
	article                                                          source.ArticleID
	operation, state, stage, redirect, failure, metadata, htmlSource string
	message, warning                                                 *string
	sourceFailure                                                    bool
	attempts, hops                                                   int
	finished                                                         *time.Time
	html, md                                                         store.Artifact
}

type legacySchedule struct {
	store.Schedule
	enabled bool
}

type legacyRun struct {
	schedule, scheduled, ran int64
	reason                   string
	batch, first, last       *int64
}

type legacyLimit struct {
	key, reason string
	until       int64
}

func readJobs(ctx context.Context, db *sql.DB, dir string) (jobPlan, error) {
	p := jobPlan{htmlOwners: make(map[int64]string)}
	err := each(ctx, db, `SELECT id,kind,state,created_at FROM batches ORDER BY id`, func(rows *sql.Rows) error {
		var b store.Batch
		if err := rows.Scan(&b.ID, &b.Kind, &b.State, &b.CreatedAt); err != nil {
			return err
		}
		p.groups = append(p.groups, b)
		return nil
	})
	if err != nil {
		return jobPlan{}, err
	}
	p.batches = int64(len(p.groups))
	if err = p.readSchedule(ctx, db); err != nil {
		return jobPlan{}, err
	}
	// В SQLite одно задание может выпустить две версии: контрольную точку и пару.
	// У следующих заданий того же HTML должен остаться один владелец иллюстраций.
	err = each(ctx, db, `SELECT j.id,j.article_id,j.batch_id,b.created_at,j.updated_at,j.operation,j.state,j.stage,
		j.attempts,j.next_at,coalesce(j.redirect_url,''),j.redirect_hops,j.error,j.warning,j.source_failure,
		coalesce(j.html_id,0),coalesce(cp.id,0),coalesce(v.md_id,0),coalesce(v.metadata,cp.metadata,''),
		coalesce(cp.id,(SELECT id FROM snapshots WHERE article_id=j.article_id AND job_id<j.id ORDER BY id DESC LIMIT 1),0),
		coalesce(a.current_snapshot_id,0),b.state,j.redirect_url IS a.url,
		(cp.id IS NULL OR cp.html_id IS j.html_id) AND (v.id IS NULL OR v.html_id IS j.html_id)
		FROM jobs j JOIN articles a ON a.id=j.article_id JOIN batches b ON b.id=j.batch_id
		LEFT JOIN snapshots cp ON cp.job_id=j.id AND cp.md_id IS NULL AND cp.article_id=j.article_id
		LEFT JOIN snapshots v ON v.job_id=j.id AND v.md_id IS NOT NULL AND v.article_id=j.article_id
		ORDER BY j.id`, func(rows *sql.Rows) error {
		var j legacyJob
		var current int64
		var batchState string
		var sameURL, sameHTML bool
		if err := rows.Scan(&j.id, &j.article, &j.batch, &j.created, &j.updated, &j.operation, &j.state, &j.stage,
			&j.attempts, &j.next, &j.redirect, &j.hops, &j.message, &j.warning, &j.sourceFailure,
			&j.html.ID, &j.checkpoint, &j.md.ID, &j.metadata, &j.expected, &current, &batchState, &sameURL, &sameHTML); err != nil {
			return err
		}
		if !sameHTML || len(p.jobs) > 0 && p.jobs[len(p.jobs)-1].id == j.id {
			return store.ErrConflict
		}
		if !validOptionalText(j.message, j.warning) || j.attempts > 8 || j.next < 0 || (j.next != 0) != (j.state == "retry_wait") {
			return store.ErrInvalid
		}
		if j.hops != 0 || j.redirect != "" {
			a, err := source.Resolve(j.redirect)
			if err != nil || j.hops == 0 || j.attempts == 0 || a.ArticleID() != j.article || a.URL != j.redirect || a.IsGeneric() && !sameURL || j.html.ID != 0 {
				return store.ErrInvalid
			}
		}
		if (j.md.ID != 0) != (j.state == "succeeded" && j.operation != "images") {
			return store.ErrInvalid
		}
		if j.operation == "images" || j.operation == "rebuild" {
			if j.expected == 0 || j.html.ID == 0 || j.attempts != 0 || j.checkpoint != 0 {
				return store.ErrInvalid
			}
		}
		switch j.state {
		case "succeeded", "failed", "cancelled":
			finished := time.UnixMilli(j.updated)
			j.finished = &finished
			if j.state == "failed" {
				if j.message == nil || *j.message == "" {
					return store.ErrInvalid
				}
				j.failure = j.failureCode()
			}
		default:
			if j.expected != current || batchState == "done" {
				return store.ErrConflict
			}
			p.unfinished++
		}
		if h := j.html.ID; h != 0 && j.operation != "images" && j.operation != "rebuild" && (p.htmlOwners[h] == "" || j.checkpoint != 0) {
			p.htmlOwners[h] = j.operationID()
		}
		p.jobs = append(p.jobs, j)
		return nil
	})
	if err != nil {
		return jobPlan{}, err
	}
	p.count = int64(len(p.jobs))
	for i := range p.jobs {
		j := &p.jobs[i]
		if err := j.resolve(ctx, db, dir, p.htmlOwners[j.html.ID]); err != nil {
			return jobPlan{}, fmt.Errorf("задание №%d: %w", j.id, err)
		}
	}
	return p, nil
}

func (j legacyJob) operationID() string { return fmt.Sprintf("legacy:%d", j.id) }

func (j legacyJob) failureCode() string {
	switch {
	case j.sourceFailure:
		return "unavailable"
	case *j.message == "HTML недоступен. Обновите статью с сайта":
		return "corrupt"
	case *j.message == "Не удалось преобразовать статью в Markdown":
		return "convert"
	case j.html.ID != 0 || j.stage == "verify":
		return "extract"
	default:
		return "http"
	}
}

func (j *legacyJob) resolve(ctx context.Context, db *sql.DB, dir, owner string) error {
	var err error
	if j.md.ID != 0 {
		j.md, err = store.ArtifactByID(ctx, db, j.article, j.md.ID)
		if err != nil || j.md.Kind != "md" {
			return store.ErrInvalid
		}
	}
	if j.html.ID == 0 {
		if j.operation == "browser" {
			return store.ErrInvalid
		}
		return nil
	}
	h, err := store.ArtifactByID(ctx, db, j.article, j.html.ID)
	if err != nil || h.Kind != "html" || owner == "" {
		return store.ErrInvalid
	}
	// После остановки browser на контрольной точке «Обработать» использует тот же ручной HTML.
	if j.operation == "images" || j.operation == "rebuild" || j.operation == "process" && h.HTMLOrigin == "manual" {
		var expected int64
		if err := db.QueryRowContext(ctx, `SELECT html_id FROM snapshots WHERE id=? AND article_id=?`, j.expected, j.article).Scan(&expected); err != nil || expected != h.ID || owner == j.operationID() {
			return store.ErrInvalid
		}
	} else if (h.HTMLOrigin == "manual") != (j.operation == "browser") {
		return store.ErrInvalid
	}
	if owner != j.operationID() {
		if j.checkpoint != 0 || j.expected == 0 && j.operation != "browser" {
			return store.ErrInvalid
		}
		if j.operation != "images" {
			j.htmlSource = owner
		}
		j.html = store.Artifact{}
		j.metadata = ""
		return nil
	}
	j.html = h
	if j.metadata != "" {
		return nil
	}
	// У ещё не опубликованного HTML нет строки snapshots. Извлекаем только
	// доступные в самом файле сведения, не подставляя данные старой редакции.
	raw, err := archive.ReadVerified(ctx, dir, h)
	if err != nil {
		return store.ErrInvalid
	}
	var addr source.Address
	if err := db.QueryRowContext(ctx, `SELECT adapter,external_key,url FROM articles WHERE id=?`, j.article).Scan(&addr.Adapter, &addr.ExternalKey, &addr.URL); err != nil {
		return err
	}
	doc, err := source.Extract(ctx, addr, raw)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		j.metadata = "{}"
		return nil
	}
	data, err := json.Marshal(doc.Meta)
	j.metadata = string(data)
	return err
}

func (p *jobPlan) readSchedule(ctx context.Context, db *sql.DB) error {
	err := each(ctx, db, `SELECT id,period,zone,cap,boundary,cursor,next_at,enabled FROM schedules ORDER BY id`, func(rows *sql.Rows) error {
		var s legacySchedule
		if err := rows.Scan(&s.ID, &s.Period, &s.Zone, &s.Cap, &s.Boundary, &s.Cursor, &s.NextAt, &s.enabled); err != nil {
			return err
		}
		if s.ID <= 0 || s.Boundary < 0 || s.Validate() != nil {
			return store.ErrInvalid
		}
		p.schedules = append(p.schedules, s)
		return nil
	})
	if err != nil {
		return err
	}
	err = each(ctx, db, `SELECT schedule_id,scheduled_at,run_at,reason,batch_id,first_seq,last_seq FROM timer_runs ORDER BY schedule_id,scheduled_at`, func(rows *sql.Rows) error {
		var r legacyRun
		if err := rows.Scan(&r.schedule, &r.scheduled, &r.ran, &r.reason, &r.batch, &r.first, &r.last); err != nil {
			return err
		}
		active := r.reason == "scheduled" || r.reason == "catchup"
		if r.ran < r.scheduled || (r.batch != nil) != active || (r.first != nil) != active || (r.last != nil) != active || active && (*r.first <= 0 || *r.last < *r.first) {
			return store.ErrInvalid
		}
		p.runs = append(p.runs, r)
		return nil
	})
	if err != nil {
		return err
	}
	return each(ctx, db, `SELECT key,until,reason FROM http_limits ORDER BY key`, func(rows *sql.Rows) error {
		var h legacyLimit
		if err := rows.Scan(&h.key, &h.until, &h.reason); err != nil {
			return err
		}
		if !validPGText(h.key) {
			return store.ErrInvalid
		}
		p.limits = append(p.limits, h)
		return nil
	})
}

func (p jobPlan) insert(ctx context.Context, tx pgx.Tx) error {
	var b pgx.Batch
	for _, g := range p.groups {
		b.Queue(`INSERT INTO public.batches(id,kind,state,created_at) VALUES($1,$2,$3,$4)`, g.ID, g.Kind, g.State, g.CreatedAt)
	}
	for _, s := range p.schedules {
		b.Queue(`INSERT INTO public.schedules(id,period,zone,cap,boundary,cursor,next_at,enabled) VALUES($1,$2,$3,$4,$5,$6,$7,$8)`, s.ID, s.Period, s.Zone, s.Cap, s.Boundary, s.Cursor, s.NextAt, s.enabled)
	}
	for _, r := range p.runs {
		b.Queue(`INSERT INTO public.timer_runs(schedule_id,scheduled_at,run_at,reason,batch_id,first_seq,last_seq) VALUES($1,$2,$3,$4,$5,$6,$7)`, r.schedule, r.scheduled, r.ran, r.reason, r.batch, r.first, r.last)
	}
	for _, h := range p.limits {
		b.Queue(`INSERT INTO public.http_limits(key,until,reason) VALUES($1,$2,$3)`, h.key, h.until, h.reason)
	}
	for _, j := range p.jobs {
		origin := "auto"
		if j.operation == "browser" && j.htmlSource == "" {
			origin = "manual"
		}
		b.Queue(`INSERT INTO public.jobs(job_no,operation_id,article_id,batch_id,created_at,finished_at,expected_snapshot_id,
			checkpoint_id,rebuild,images_only,cancelled,failure,attempts,next_at,redirect_url,redirect_hops,
			html_origin,html_source,html_key,html_size,html_sha256,html_confirmed,metadata,md_key,md_size,md_sha256,md_confirmed,images_incomplete,
			legacy_operation,legacy_stage,legacy_error,legacy_warning,legacy_source_failure,legacy_updated_at,legacy_html)
			OVERRIDING SYSTEM VALUE VALUES($1,$2,$3,$4,$5,$6,nullif($7::bigint,0),nullif($8::bigint,0),$9,$10,$11,nullif($12,''),$13,$14,$15,$16,
			$17,nullif($18,''),nullif($19,''),nullif($20::bigint,0),nullif($21,''),$22,nullif($23,'')::jsonb,
			nullif($24,''),nullif($25::bigint,0),nullif($26,''),$27,$28,$29,$30,$31,$32,$33,$34,$22)`,
			j.id, j.operationID(), j.article, j.batch, time.UnixMilli(j.created), j.finished, j.expected, j.checkpoint,
			j.operation == "rebuild", j.operation == "images", j.state == "cancelled", j.failure, j.attempts, j.next, j.redirect, j.hops,
			origin, j.htmlSource, j.html.Key, j.html.Size, j.html.SHA256, j.html.ID != 0, j.metadata, j.md.Key, j.md.Size, j.md.SHA256, j.md.ID != 0, j.warning != nil && *j.warning != "",
			j.operation, j.stage, j.message, j.warning, j.sourceFailure, j.updated)
	}
	return tx.SendBatch(ctx, &b).Close()
}
