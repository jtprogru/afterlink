package migrate

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jtprogru/afterlink/internal/archive"
	"github.com/jtprogru/afterlink/internal/postgres"
	"github.com/jtprogru/afterlink/internal/search"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

// Plan хранит только описания. Файлы перечитываем с проверкой непосредственно перед PUT.
type Plan struct {
	Summary
	RequiredBytes int64
	dir           string
	addresses     [32]byte
	articles      []articleRow
	objects       []store.Artifact
	snapshots     []edition
	images        []imageRow
	archivedMIME  map[int64]string
	feeds         feedPlan
	jobs          jobPlan
}

type articleRow struct {
	id                             source.ArticleID
	address                        source.Address
	origin, status                 string
	seq, created, updated, current int64
	checked, unavailable           *int64
	problem, checkError            *string
	meta                           source.Metadata
}
type edition struct {
	id, html, md, created, job int64
	article                    source.ArticleID
	meta                       source.Metadata
}
type imageRow struct {
	html, img  int64
	hash, mime string
}

func (p *Plan) Report() string {
	return fmt.Sprintf("articles=%d snapshots=%d objects=%d bytes=%d jobs=%d unfinished=%d batches=%d feeds=%d merged=%d conflicts=%d discoveries=%d origins=%d estimated_bytes=%d", p.Articles, p.Snapshots, p.Objects, p.Bytes, p.jobs.count, p.jobs.unfinished, p.jobs.batches, p.feeds.count, p.feeds.merged, p.feeds.conflicts, p.feeds.discoveries, p.feeds.origins, p.RequiredBytes)
}

// Prepare выполняет одинаковые проверки копии для пробы и записи. Адреса и ошибки SQL наружу не передаются.
func Prepare(ctx context.Context, dir string) (*Plan, error) {
	p := &Plan{dir: dir}
	mime := map[int64]string{}
	var mdBytes int64
	object := func(a store.Artifact, data []byte) error {
		p.objects = append(p.objects, a)
		if a.Kind == "img" {
			mime[a.ID] = http.DetectContentType(data)
		}
		if a.Kind == "md" {
			mdBytes += a.Size
		}
		return nil
	}
	inspect := func(s *store.Store) error {
		digest := sha256.New()
		if _, err := s.ExportArticles(ctx, digest); err != nil {
			return errors.New("не удалось сверить адреса статей")
		}
		copy(p.addresses[:], digest.Sum(nil))
		if err := p.catalog(ctx, s.DB, mime); err != nil {
			return errors.New("не удалось сопоставить статьи, снимки или изображения")
		}
		var err error
		p.feeds, err = readFeeds(ctx, s.DB)
		if err != nil {
			return errors.New("не удалось сопоставить подписки или находки")
		}
		p.jobs, err = readJobs(ctx, s.DB, dir)
		if err != nil {
			return errors.New("не удалось сопоставить задания или расписания")
		}
		for _, im := range p.images {
			if p.jobs.htmlOwners[im.html] == "" {
				return errors.New("не определён владелец иллюстрации")
			}
		}
		return nil
	}
	summary, err := checkSource(ctx, dir, object, inspect)
	if err != nil {
		return nil, err
	}
	p.Summary = summary
	st, err := os.Stat(filepath.Join(dir, "afterlink.sqlite3"))
	if err != nil {
		return nil, errors.New("не удалось оценить размер копии")
	}
	// Оценка для общего диска стенда: архив, накладные расходы объектов, БД с WAL и FTS.
	p.RequiredBytes = (64 << 20) + p.Bytes + p.Objects*(16<<10) + 4*st.Size() + 32*mdBytes
	if p.RequiredBytes <= 0 || p.Articles != int64(len(p.articles)) || p.Snapshots != int64(len(p.snapshots)) {
		return nil, store.ErrConflict
	}
	return p, nil
}

func each(ctx context.Context, db *sql.DB, query string, scan func(*sql.Rows) error) error {
	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		if err := scan(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}

// PostgreSQL не принимает NUL даже в строках jsonb. Не заменяем неверный UTF-8 при декодировании JSON.
func validPGText(fields ...string) bool {
	for _, field := range fields {
		if !utf8.ValidString(field) || strings.ContainsRune(field, 0) {
			return false
		}
	}
	return true
}

func validOptionalText(fields ...*string) bool {
	for _, field := range fields {
		if field != nil && !validPGText(*field) {
			return false
		}
	}
	return true
}

func validMetadata(m source.Metadata) bool {
	return validPGText(m.Title, m.Author, m.Complexity, m.PublishedAt, m.ModifiedAt) && validPGText(m.Hubs...) && validPGText(m.Labels...)
}

func (p *Plan) catalog(ctx context.Context, db *sql.DB, mime map[int64]string) error {
	files := map[int64]store.Artifact{}
	for _, a := range p.objects {
		files[a.ID] = a
	}
	current := map[int64]articleRow{}
	err := each(ctx, db, `SELECT id,adapter,external_key,url,seq,origin,created_at,updated_at,coalesce(current_snapshot_id,0),status,
  title,author,coalesce(published_at,''),coalesce(modified_at,''),complexity,hubs,labels,checked_at,unavailable_since,error,check_error FROM articles ORDER BY seq`, func(rows *sql.Rows) error {
		var a articleRow
		var hubs, labels []byte
		m := &a.meta
		err := rows.Scan(&a.id, &a.address.Adapter, &a.address.ExternalKey, &a.address.URL, &a.seq, &a.origin, &a.created, &a.updated, &a.current, &a.status, &m.Title, &m.Author, &m.PublishedAt, &m.ModifiedAt, &m.Complexity, &hubs, &labels, &a.checked, &a.unavailable, &a.problem, &a.checkError)
		if err != nil || !utf8.Valid(hubs) || !utf8.Valid(labels) || json.Unmarshal(hubs, &m.Hubs) != nil || json.Unmarshal(labels, &m.Labels) != nil ||
			!validMetadata(*m) || !validOptionalText(a.problem, a.checkError) || (a.current == 0) != (a.status == "waiting") && a.status != "check" {
			return store.ErrInvalid
		}
		if a.current != 0 {
			current[a.current] = a
		}
		p.articles = append(p.articles, a)
		return nil
	})
	if err != nil {
		return err
	}
	err = each(ctx, db, `SELECT id,article_id,html_id,coalesce(md_id,0),created_at,job_id,metadata FROM snapshots ORDER BY id`, func(rows *sql.Rows) error {
		var s edition
		var raw []byte
		if err := rows.Scan(&s.id, &s.article, &s.html, &s.md, &s.created, &s.job, &raw); err != nil || !utf8.Valid(raw) || json.Unmarshal(raw, &s.meta) != nil || !validMetadata(s.meta) {
			return store.ErrInvalid
		}
		if a, ok := current[s.id]; ok {
			if a.status != "check" && (s.md == 0) != (a.status == "html") {
				return store.ErrConflict
			}
			if s.md != 0 {
				md := files[s.md]
				if md.Kind != "md" || md.ArticleID != s.article {
					return store.ErrConflict
				}
				data, err := archive.ReadVerified(ctx, p.dir, md)
				if err != nil {
					return err
				}
				if _, _, err := search.IndexParts(ctx, a.meta.Title, string(data)); err != nil {
					return err
				}
			}
		}
		p.snapshots = append(p.snapshots, s)
		return nil
	})
	if err != nil {
		return err
	}
	err = each(ctx, db, `SELECT html_id,img_id,url_hash,mime FROM images ORDER BY img_id`, func(rows *sql.Rows) error {
		var i imageRow
		if err := rows.Scan(&i.html, &i.img, &i.hash, &i.mime); err != nil || mime[i.img] != i.mime {
			return store.ErrInvalid
		}
		delete(mime, i.img)
		p.images = append(p.images, i)
		return nil
	})
	// При замене иллюстрации SQLite сохраняет прежний файл без ссылки из images.
	p.archivedMIME = mime
	return err
}

func (p *Plan) Transfer(ctx context.Context, c *pgx.Conn, b postgres.Objects) error {
	if p.RequiredBytes <= 0 {
		return store.ErrInvalid
	}
	return postgres.Import(ctx, c, b, func(tx pgx.Tx) error { return p.insert(ctx, tx) }, func(l *postgres.Library) error {
		for _, a := range p.objects {
			data, err := archive.ReadVerified(ctx, p.dir, a)
			if err != nil {
				return err
			}
			if err := l.Health(ctx); err != nil {
				return err
			}
			if err = b.PutIfAbsent(ctx, a.Key, data); err != nil {
				return err
			}
		}
		stats, err := l.WalkArchive(ctx, nil)
		if err != nil {
			return err
		}
		if int64(stats.Objects) != p.Objects || stats.Bytes != p.Bytes || stats.NotUploaded != 0 || stats.Unreferenced != 0 {
			return store.ErrConflict
		}
		if _, err = l.RebuildIndex(ctx); err != nil {
			return err
		}
		digest := sha256.New()
		n, err := l.ExportArticles(ctx, digest)
		if err != nil {
			return err
		}
		if int64(n) != p.Articles || [32]byte(digest.Sum(nil)) != p.addresses {
			return store.ErrConflict
		}
		n, _, err = l.ExportFeeds(ctx, io.Discard, "")
		if err != nil {
			return err
		}
		if int64(n) != p.feeds.count {
			return store.ErrConflict
		}
		return pgx.BeginTxFunc(ctx, c, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
			return p.verifyRows(ctx, tx)
		})
	})
}

func (p *Plan) insert(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, `SET CONSTRAINTS ALL DEFERRED`); err != nil {
		return err
	}
	for _, a := range p.articles {
		_, err := tx.Exec(ctx, `INSERT INTO public.articles(id,adapter,external_key,url,seq,origin,created_at,initial_metadata,needs_check,updated_at,checked_at,unavailable_since,error,check_error)
    VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14)`, a.id, a.address.Adapter, a.address.ExternalKey, a.address.URL, a.seq, a.origin, time.UnixMilli(a.created), a.meta, a.status == "check", a.updated, a.checked, a.unavailable, a.problem, a.checkError)
		if err != nil {
			return err
		}
	}
	for _, a := range p.objects {
		_, err := tx.Exec(ctx, `INSERT INTO public.artifacts(id,article_id,kind,object_key,size,sha256,html_origin,archived_mime)
			VALUES($1,$2,$3,$4,$5,$6,nullif($7,''),nullif($8,''))`, a.ID, a.ArticleID, a.Kind, a.Key, a.Size, a.SHA256, a.HTMLOrigin, p.archivedMIME[a.ID])
		if err != nil {
			return err
		}
	}
	if err := p.jobs.insert(ctx, tx); err != nil {
		return err
	}
	for _, s := range p.snapshots {
		_, err := tx.Exec(ctx, `INSERT INTO public.snapshots(id,article_id,operation_id,html_id,md_id,created_at,metadata) VALUES($1,$2,$3,$4,nullif($5::bigint,0),$6,$7)`, s.id, s.article, fmt.Sprintf("legacy:%d", s.job), s.html, s.md, time.UnixMilli(s.created), s.meta)
		if err != nil {
			return err
		}
	}
	for _, a := range p.articles {
		if a.current == 0 {
			continue
		}
		tag, err := tx.Exec(ctx, `UPDATE public.articles a SET current_snapshot_id=s.id,revision=(s.md_id IS NOT NULL)::int FROM public.snapshots s WHERE a.id=$1 AND s.article_id=a.id AND s.id=$2`, a.id, a.current)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return store.ErrConflict
		}
	}
	if _, err := tx.Exec(ctx, `INSERT INTO public.outbox(article_id,revision,snapshot_id)
		SELECT id,revision,current_snapshot_id FROM public.articles WHERE revision>0`); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO public.metadata_overrides(article_id,snapshot_id,title,author,imported_metadata)
 SELECT a.id,s.id,a.initial_metadata->>'Title',a.initial_metadata->>'Author',a.initial_metadata FROM public.articles a JOIN public.snapshots s ON s.id=a.current_snapshot_id WHERE a.initial_metadata<>s.metadata`); err != nil {
		return err
	}
	for _, i := range p.images {
		tag, err := tx.Exec(ctx, `INSERT INTO public.images(article_id,operation_id,url_hash,object_key,size,sha256,mime,img_id)
   SELECT article_id,$1,$2,object_key,size,sha256,$3,id FROM public.artifacts WHERE id=$4 AND kind='img'`, p.jobs.htmlOwners[i.html], i.hash, i.mime, i.img)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return store.ErrConflict
		}
	}
	if err := p.feeds.insert(ctx, tx); err != nil {
		return err
	}
	for table, col := range map[string]string{"artifacts": "id", "snapshots": "id", "batches": "id", "jobs": "job_no", "schedules": "id", "feeds": "feed_id", "subscriptions": "subscription_id", "discoveries": "discovery_id"} {
		if _, err := tx.Exec(ctx, `SELECT setval(pg_get_serial_sequence('public.`+table+`','`+col+`'),coalesce(max(`+col+`),1),count(*)>0) FROM public.`+table); err != nil {
			return err
		}
	}
	var valid bool
	err := tx.QueryRow(ctx, `SELECT (SELECT count(*) FROM public.jobs)=$1 AND (SELECT count(*) FROM public.batches)=$2
  AND (SELECT count(*) FROM public.jobs WHERE finished_at IS NULL)=$3 AND (SELECT count(*) FROM public.discoveries)=$4
  AND (SELECT count(*) FROM public.discovery_origins)=$5 AND NOT EXISTS(SELECT FROM public.jobs WHERE token IS NOT NULL)
  AND NOT EXISTS(SELECT FROM public.feeds WHERE lease_token IS NOT NULL)
  AND NOT EXISTS(SELECT FROM public.subscriptions WHERE state NOT IN ('paused','retired') OR source_id IS NOT NULL OR subscription_id<>feed_id)`, p.jobs.count, p.jobs.batches, p.jobs.unfinished, p.feeds.discoveries, p.feeds.origins).Scan(&valid)
	if err == nil && !valid {
		return store.ErrConflict
	}
	return err
}
