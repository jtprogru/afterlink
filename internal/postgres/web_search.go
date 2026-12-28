package postgres

import (
	"context"
	"errors"
	"net/url"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jtprogru/afterlink/internal/archive"
	"github.com/jtprogru/afterlink/internal/search"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

// Связи и имена лент меняют выдачу без изменения редакции и без переиндексации.
const searchCoverageSQL = `SELECT count(*), count(*) FILTER (WHERE s.md_id IS NULL), count(idx.article_id),
		(SELECT search_generation FROM public.library_meta WHERE singleton)::text || ':' ||
		encode(sha256(convert_to(coalesce(string_agg(concat_ws(':',a.seq,a.revision,s.id,idx.md_sha256,origins.feeds),',' ORDER BY a.seq)
			FILTER (WHERE s.md_id IS NOT NULL),''),'UTF8')),'hex')
		FROM public.articles a LEFT JOIN public.checked_snapshots s ON s.id=a.current_snapshot_id AND s.article_id=a.id
		LEFT JOIN public.artifacts m ON m.id=s.verified_md_id
		LEFT JOIN (SELECT d.article_id, ` + originList + `WHERE d.article_id IS NOT NULL GROUP BY d.article_id)
			AS origins(article_id,feeds) ON origins.article_id=a.id ` + bulkIndex

func (l *Library) searchCoverage(ctx context.Context) (search.Coverage, error) {
	var c search.Coverage
	err := l.conn.QueryRow(ctx, searchCoverageSQL).Scan(&c.Total, &c.WithoutMD, &c.Documents, &c.Generation)
	if err != nil {
		return c, search.ErrUnavailable
	}
	c.Generation = l.id + ":" + search.MapVersion + ":" + c.Generation
	c.Changed = c.Total - c.WithoutMD - c.Documents
	c.Verified = c.Documents
	return c, nil
}

func (l *Library) Find(ctx context.Context, v url.Values) (search.Results, error) {
	return l.find(ctx, v, 4096)
}

func (l *Library) find(ctx context.Context, v url.Values, budget int) (search.Results, error) {
	var r search.Results
	if err := l.checkBinding(ctx); err != nil {
		return r, err
	}
	var err error
	r.Subscriptions, err = subscriptions(ctx, l.conn)
	if err != nil {
		return r, search.ErrUnavailable
	}
	q, err := search.ParseQuery(v, &r)
	if err != nil {
		return r, err
	}
	rows, err := l.conn.Query(ctx, `SELECT DISTINCT adapter COLLATE "C" FROM public.articles ORDER BY 1 LIMIT 100`)
	if err != nil {
		return r, search.ErrUnavailable
	}
	r.Sites, err = pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return r, search.ErrUnavailable
	}
	if err := q.IncludeSite(&r, func(site string) (bool, error) {
		var found bool
		if err := l.conn.QueryRow(ctx, `SELECT EXISTS(SELECT FROM public.articles WHERE adapter=$1)`, site).Scan(&found); err != nil {
			return false, search.ErrUnavailable
		}
		return found, nil
	}); err != nil {
		return r, err
	}
	r.Coverage, err = l.searchCoverage(ctx)
	if err != nil {
		return r, err
	}
	before := r.Generation
	r.BindGeneration(v)
	if r.Empty || r.Changed || r.Documents == 0 {
		return r, nil
	}
	terms, err := search.CandidateTerms(v.Get("q"))
	if err != nil {
		return r, err
	}
	if err := l.collectSearch(ctx, q, v, terms, budget, &r); err != nil {
		return search.Results{}, err
	}
	// Перепроверяем всю страницу после последнего GET, в том числе уже
	// пройденные статьи, от которых зависит смещение страницы.
	after, err := l.searchCoverage(ctx)
	if err != nil {
		return search.Results{}, err
	}
	if after.Generation != before {
		r.Coverage = after
		r.BindGeneration(v)
		r.Changed, r.More, r.Hits = true, false, nil
	}
	return r, nil
}

// Ранжируем один раз до ограничения выдачи. Между порциями держим только номера.
const webCandidatesSQL = rankedCandidates + `SELECT a.seq` + rankedSource + `
	WHERE ($2='' OR a.adapter=$2) AND ($3='' OR left(coalesce(o.imported_metadata,s.metadata)->>'PublishedAt',10)>=$3)
	AND ($4='' OR (coalesce(o.imported_metadata,s.metadata)->>'PublishedAt'<>'' AND left(coalesce(o.imported_metadata,s.metadata)->>'PublishedAt',10)<=$4))
	AND ($7='' OR idx.author_fold=$7)
	AND ($5='' OR EXISTS (SELECT FROM public.discoveries d JOIN public.discovery_origins o USING(discovery_id)
		WHERE d.article_id=a.id AND o.subscription_id=nullif($5,'')::bigint))` + rankOrder + ` LIMIT $6`

const webProjectionSQL = currentDocument + `,idx.blocks,` + articleSubscriptions + currentSource + completeIndex +
	`WHERE a.seq=ANY($1::bigint[]) ORDER BY array_position($1,a.seq)`

type webCandidate struct {
	document
	subscriptions []store.LibrarySubscription
}

func (l *Library) collectSearch(ctx context.Context, q search.Query, v url.Values, terms []string, budget int, r *search.Results) error {
	skip := (r.Page - 1) * r.Size
	rows, err := l.conn.Query(ctx, webCandidatesSQL, terms, v.Get("site"), v.Get("published_from"), v.Get("published_to"), v.Get("subscription_id"), budget+1, search.FoldAuthor(v.Get("author")))
	if err != nil {
		return search.ErrUnavailable
	}
	seqs, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return search.ErrUnavailable
	}
	remaining := r.Size
	for batch := range slices.Chunk(seqs[:min(len(seqs), budget)], 64) {
		rows, err := l.conn.Query(ctx, webProjectionSQL, batch)
		if err != nil {
			return search.ErrUnavailable
		}
		var docs []webCandidate
		for rows.Next() {
			var d webCandidate
			var blocks []search.ProjectedBlock
			if err := d.scan(rows, &blocks, &d.subscriptions); err != nil {
				rows.Close()
				return search.ErrDamaged
			}
			if !q.MatchesAuthor(d.Author) || !q.MatchesProjection(d.Title, blocks) {
				continue
			}
			if addr, err := source.Resolve(d.URL); err != nil || addr.ArticleID() != d.ID || addr.URL != d.URL || addr.Adapter != d.Site {
				r.Skipped = true
				continue
			}
			// Границы страниц определяет проекция: временный отказ GET не сдвигает следующую страницу.
			if skip > 0 {
				skip--
				continue
			}
			if remaining == 0 {
				r.More = r.Page < 1000
				r.Incomplete = !r.More
				break
			}
			remaining--
			docs = append(docs, d)
		}
		rows.Close()
		if rows.Err() != nil {
			return search.ErrUnavailable
		}
		for _, d := range docs {
			if err := ctx.Err(); err != nil {
				return err
			}
			md, err := archive.ReadBlobVerified(ctx, l.objects, d.MD)
			if err != nil {
				r.Skipped = true
				continue
			}
			hit, ok, err := q.VerifyEvidence(ctx, d.SearchDocument, string(md))
			if err != nil || !ok {
				r.Skipped = true
				continue
			}
			hit.Subscriptions = d.subscriptions
			r.Hits = append(r.Hits, hit)
		}
		if r.More || r.Incomplete {
			return nil
		}
	}
	r.Incomplete = len(seqs) > budget
	return nil
}

func (l *Library) Fragment(ctx context.Context, id source.ArticleID, snapshot int64, number int, version string) (search.Evidence, error) {
	var empty search.Evidence
	if snapshot < 1 || number < 1 {
		return empty, store.ErrNotFound
	}
	if err := l.checkBinding(ctx); err != nil {
		return empty, err
	}
	var d document
	var block *search.ProjectedBlock
	err := d.scan(l.conn.QueryRow(ctx, currentDocument+`,idx.blocks->$3::int`+currentSource+completeIndex+
		`WHERE a.id=$1 AND s.id=$2`, id, snapshot, number-1), &block)
	if errors.Is(err, pgx.ErrNoRows) {
		var exists bool
		if err := l.conn.QueryRow(ctx, `SELECT EXISTS(SELECT FROM public.snapshots WHERE article_id=$1 AND id=$2 AND md_id IS NOT NULL)`, id, snapshot).Scan(&exists); err != nil {
			return empty, search.ErrUnavailable
		}
		if !exists {
			return empty, store.ErrNotFound
		}
		return empty, search.ErrChanged
	}
	if err != nil {
		return empty, search.ErrUnavailable
	}
	if version != search.MapVersion {
		return empty, search.ErrChanged
	}
	if block == nil {
		return empty, store.ErrNotFound
	}
	md, err := archive.ReadBlobVerified(ctx, l.objects, d.MD)
	if err != nil {
		return empty, search.ErrFile
	}
	e, err := search.VerifyFragment(ctx, d.SearchDocument, string(md), number, *block)
	if err != nil {
		return empty, err
	}
	var after document
	err = after.scan(l.conn.QueryRow(ctx, currentDocument+currentSource+completeIndex+`WHERE a.id=$1`, id))
	if errors.Is(err, pgx.ErrNoRows) || err == nil && after != d {
		return empty, search.ErrChanged
	}
	if err != nil {
		return empty, search.ErrUnavailable
	}
	return e, nil
}
