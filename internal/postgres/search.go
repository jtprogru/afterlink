package postgres

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jtprogru/afterlink/internal/archive"
	"github.com/jtprogru/afterlink/internal/logging"
	"github.com/jtprogru/afterlink/internal/search"
	"github.com/jtprogru/afterlink/internal/store"
)

const currentDocument = `SELECT a.id,a.seq,a.current_snapshot_id,a.revision,a.adapter,a.url,
	coalesce(o.title,s.metadata->>'Title'),coalesce(o.author,s.metadata->>'Author'),
	coalesce(o.imported_metadata,s.metadata)->>'PublishedAt' AS published_at,m.id AS md_id,m.object_key,m.size,m.sha256`
const currentSource = ` FROM public.articles a
	JOIN public.checked_snapshots s ON s.id=a.current_snapshot_id AND s.article_id=a.id
	JOIN public.artifacts m ON m.id=s.verified_md_id
	LEFT JOIN public.metadata_overrides o ON o.article_id=a.id AND o.snapshot_id=s.id `

type document struct {
	store.SearchDocument
	revision int64
}

func (d *document) scan(row pgx.Row, extra ...any) error {
	fields := []any{&d.ID, &d.Seq, &d.SnapshotID, &d.revision, &d.Site, &d.URL, &d.Title, &d.Author, &d.PublishedAt, &d.MD.ID, &d.MD.Key, &d.MD.Size, &d.MD.SHA256}
	if err := row.Scan(append(fields, extra...)...); err != nil {
		return err
	}
	d.MD.ArticleID, d.MD.Kind = d.ID, "md"
	return d.MD.Validate()
}

// У каждой части сохраняем позиции и вес поля для ts_rank_cd.
func indexColumns(parts []search.Part, blocks []search.ProjectedBlock) (blockNo, partNo []int32, text, weight []string) {
	blockNo, partNo = make([]int32, len(parts)), make([]int32, len(parts))
	text, weight = make([]string, len(parts)), make([]string, len(parts))
	for i, p := range parts {
		blockNo[i], partNo[i], text[i] = int32(p.Block), int32(p.Number), p.Words()
		switch {
		case p.Block == 0:
			weight[i] = "A"
		case blocks[p.Block-1].Kind == "heading":
			weight[i] = "B"
		default:
			weight[i] = "D"
		}
	}
	return
}

const weightedTerms = `setweight(to_tsvector('simple',words),weight::"char")`

var errRevisionChanged = fmt.Errorf("редакция изменилась во время индексации: %w", store.ErrConflict)

type projection struct {
	document
	parts  []search.Part
	blocks []search.ProjectedBlock
}

type indexReadError struct{ error }

func (e indexReadError) Unwrap() error { return e.error }

// Даже для старого события читаем текущую редакцию.
func (l *Library) project(ctx context.Context, e indexEvent) (*projection, error) {
	d := new(projection)
	err := d.scan(l.conn.QueryRow(ctx, currentDocument+currentSource+`
		WHERE a.id=$1 AND a.revision>=$2`, e.article, e.revision))
	if err != nil {
		return nil, err
	}
	md, err := archive.ReadBlobVerified(ctx, l.objects, d.MD)
	if err != nil {
		return nil, indexReadError{err}
	}
	d.parts, d.blocks, err = search.IndexParts(ctx, d.Title, string(md))
	return d, err
}

func (l *Library) applyIndex(ctx context.Context, e indexEvent, acknowledge bool) error {
	d, err := l.project(ctx, e)
	if err != nil {
		return err
	}
	err = l.write(ctx, func(tx pgx.Tx) error {
		var current bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1`+currentSource+` WHERE a.id=$1 AND s.id=$2 AND a.revision=$3 AND m.id=$4 AND m.sha256=$5)`, d.ID, d.SnapshotID, d.revision, d.MD.ID, d.MD.SHA256).Scan(&current); err != nil {
			return err
		}
		if !current {
			return errRevisionChanged
		}
		// Версию определяет статья под блокировкой, а не восстанавливаемая проекция.
		if err := d.save(ctx, tx, "public.search_"); err != nil || !acknowledge {
			return err
		}
		_, err := l.finishIndex(ctx, tx, e, true)
		return err
	})
	if err == nil && acknowledge {
		logging.Stats(ctx).Indexed()
		e.logger(ctx).Info("Событие индекса подтверждено", "event", "index.delivered", "indexed_snapshot_id", d.SnapshotID)
	}
	return err
}

func (d *projection) save(ctx context.Context, tx pgx.Tx, prefix string) error {
	_, err := tx.Exec(ctx, `INSERT INTO `+prefix+`documents(article_id,snapshot_id,revision,md_sha256,blocks,part_count,author_fold)
			VALUES($1,$2,$3,$4,$5,$6,$7) ON CONFLICT(article_id) DO UPDATE SET snapshot_id=excluded.snapshot_id,
			revision=excluded.revision,md_sha256=excluded.md_sha256,blocks=excluded.blocks,part_count=excluded.part_count,author_fold=excluded.author_fold`,
		d.ID, d.SnapshotID, d.revision, d.MD.SHA256, d.blocks, len(d.parts), search.FoldAuthor(d.Author))
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM `+prefix+`parts WHERE article_id=$1`, d.ID); err != nil {
		return err
	}
	// До 1,62 МиБ лексем на запрос, но одна транзакция на весь документ.
	for batch := range slices.Chunk(d.parts, 128) {
		blockNo, partNo, text, weight := indexColumns(batch, d.blocks)
		_, err = tx.Exec(ctx, `INSERT INTO `+prefix+`parts(article_id,block_no,part_no,terms)
				SELECT $1,b,n,`+weightedTerms+` FROM unnest($2::int[],$3::int[],$4::text[],$5::text[]) AS p(b,n,words,weight)`, d.ID, blockNo, partNo, text, weight)
		if err != nil {
			return err
		}
	}
	return nil
}

const currentIndex = ` JOIN public.search_documents idx
	ON idx.article_id=a.id AND idx.snapshot_id=a.current_snapshot_id AND idx.revision=a.revision AND idx.md_sha256=m.sha256 `

// Сверяем полноту при чтении проекций, не внутри вычисления ранга.
const completeIndex = currentIndex + `AND idx.part_count=(SELECT count(*) FROM public.search_parts sp WHERE sp.article_id=idx.article_id) `

// При сверке всей библиотеки считаем части за один проход, а не для каждой пары в JOIN.
const bulkIndex = ` LEFT JOIN (SELECT article_id,count(*) AS n FROM public.search_parts GROUP BY article_id) pc
	ON pc.article_id=a.id LEFT ` + currentIndex + `AND idx.part_count=coalesce(pc.n,0) `

// Сумма лучших частей по каждому слову: повторяющиеся абзацы не дают
// длинной статье преимущества только из-за числа блоков.
const rankedCandidates = `WITH candidates AS MATERIALIZED (
	SELECT article_id,sum(best::numeric) AS score FROM (
		SELECT p.article_id,t.term,max(ts_rank_cd(p.terms,plainto_tsquery('simple',t.term))) AS best
		FROM unnest($1::text[]) AS t(term)
		JOIN public.search_parts p ON p.terms @@ plainto_tsquery('simple',t.term)
		GROUP BY p.article_id,t.term) matches
	GROUP BY article_id HAVING count(*)=cardinality($1::text[])) `

const rankedSource = currentSource + ` JOIN candidates c ON c.article_id=a.id ` + currentIndex
const rankOrder = ` ORDER BY c.score DESC,a.seq`
const searchCandidatesSQL = rankedCandidates + currentDocument + `,idx.blocks` + rankedSource + rankOrder

// FindFirst is the single-hit storage probe, not the paginated user search.
func (l *Library) FindFirst(ctx context.Context, raw string) (search.Hit, bool, error) {
	terms, err := search.CandidateTerms(raw)
	if err != nil || len(terms) == 0 {
		return search.Hit{}, false, err
	}
	if err := l.checkBinding(ctx); err != nil {
		return search.Hit{}, false, err
	}
	rows, err := l.conn.Query(ctx, searchCandidatesSQL, terms)
	if err != nil {
		return search.Hit{}, false, err
	}
	defer rows.Close()
	for rows.Next() {
		var d document
		var blocks []search.ProjectedBlock
		if err := d.scan(rows, &blocks); err != nil {
			return search.Hit{}, false, err
		}
		ok, err := search.MatchesProjection(raw, d.Title, blocks)
		if err != nil {
			return search.Hit{}, false, err
		}
		if !ok {
			continue
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return search.Hit{}, false, err
		}
		md, err := archive.ReadBlobVerified(ctx, l.objects, d.MD)
		if err != nil {
			return search.Hit{}, false, err
		}
		hit, ok, err := search.VerifyEvidence(ctx, raw, d.SearchDocument, string(md))
		if err != nil {
			return search.Hit{}, false, err
		}
		var current bool
		err = l.conn.QueryRow(ctx, `SELECT EXISTS(SELECT FROM public.articles WHERE id=$1 AND current_snapshot_id=$2 AND revision=$3)`, d.ID, d.SnapshotID, d.revision).Scan(&current)
		if err != nil {
			return search.Hit{}, false, err
		}
		if !current || !ok {
			return search.Hit{}, false, store.ErrConflict
		}
		return hit, true, nil
	}
	return search.Hit{}, false, rows.Err()
}
