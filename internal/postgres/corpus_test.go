//go:build pgcorpus

package postgres

import (
	"context"
	"fmt"
	"html"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jtprogru/afterlink/internal/article"
	"github.com/jtprogru/afterlink/internal/search"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
	"github.com/jtprogru/afterlink/internal/testcorpus"
)

func corpusCheck(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestPostgresCorpus(t *testing.T) {
	ctx := t.Context()
	cfg, err := pgx.ParseConfig("sslmode=disable")
	if err != nil || cfg.Host != "127.0.0.1" || cfg.Database != "afterlink_corpus" || cfg.User != "afterlink" || cfg.Password == "" || cfg.Port == 15432 || len(cfg.Fallbacks) != 0 {
		t.Fatal("для одноразовой БД выполните make storage-corpus")
	}
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		t.Fatal("не удалось подключиться к одноразовой БД")
	}
	defer func() { corpusCheck(t, conn.Close(context.Background())) }()
	corpusCheck(t, checkEmpty(ctx, conn))
	var environment string
	corpusCheck(t, conn.QueryRow(ctx, `SELECT concat_ws(' / ', version(), current_setting('server_encoding'), datctype, datcollate) FROM pg_database WHERE datname=current_database()`).Scan(&environment))
	t.Log(environment)
	for _, n := range []int{100, 5000} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			tx, err := conn.Begin(ctx)
			corpusCheck(t, err)
			defer func() { corpusCheck(t, tx.Rollback(context.Background())) }()
			_, err = tx.Exec(ctx, schema)
			corpusCheck(t, err)
			docs := corpusDocuments(t, n)
			loadCorpus(t, tx, docs)
			compareCorpus(t, tx, docs)
			if n == 5000 {
				for _, raw := range []string{"SIGTERM", "C++"} {
					terms, err := search.CandidateTerms(raw)
					corpusCheck(t, err)
					rows, err := tx.Query(ctx, "EXPLAIN (ANALYZE, BUFFERS) "+searchCandidatesSQL, terms)
					corpusCheck(t, err)
					plan, err := pgx.CollectRows(rows, pgx.RowTo[string])
					corpusCheck(t, err)
					t.Logf("%s:\n%s", raw, strings.Join(plan, "\n"))
				}
			}
		})
	}
}

type corpusDocument struct {
	store.SearchDocument
	md string
}

var longTerm = strings.Repeat("𐐀", 512) // 2048 байт при допустимых 512 рунах запроса.

func corpusDocuments(t *testing.T, n int) []corpusDocument {
	docs := make([]corpusDocument, n)
	for i := 1; i <= n; i++ {
		title, body := testcorpus.Article(i)
		switch i {
		case 7:
			body += " C++17"
		case 19:
			title += " Gateway"
			body += "foo/bar api.example.com --dry-run v1.2.3 OR из сбой GraphQL kube-apiserver systemd-resolved Go 503"
		case 20:
			body += "Golang disk extra pressure ЁЖ K ſ ς е\u0308\n\nedge\n\nphrase\n\n```\nedge   phrase\n```"
		case 21:
			body += "```\n" + strings.Repeat("x ", 199) + "edge phrase\n```"
		case 22, 23, 24:
			body += strings.Repeat("x ", []int{255, 256, 300}[i-22]) + "y"
		case 25, 26:
			body += "```\n" + strings.Repeat("z ", 16381+i-25) + "alpha beta\n```"
		case 27:
			body += strings.Repeat("я", 1024) + " хвост " + strings.ToLower(longTerm)
		case 28:
			var log strings.Builder
			for j := range 40000 {
				fmt.Fprintf(&log, "%032d\n", j)
			}
			body += "```\n" + log.String() + "endlog\n```"
		}
		switch i % 10 {
		case 0:
			body += "\n\nc"
		case 9:
			body += "\n\nC#"
		}
		addr, err := source.Resolve(fmt.Sprintf("https://habr.com/ru/articles/%d/", i))
		corpusCheck(t, err)
		d := store.SearchDocument{ID: addr.ArticleID(), Seq: int64(i), SnapshotID: int64(i), Title: title, Site: addr.Adapter, URL: addr.URL, Author: "Ирина"}
		docs[i-1] = corpusDocument{d, "# " + title + "\n\n[Оригинал](" + addr.URL + ")\n\nСложность: Не указана" + article.HeaderBoundary + body}
	}
	return docs
}

func (d corpusDocument) html() string {
	_, body, _ := strings.Cut(d.md, article.HeaderBoundary)
	return fmt.Sprintf(`<article data-article-id="%d"><h1>%s</h1><div id="post-content-body"><pre>%s</pre></div></article>`, d.Seq, html.EscapeString(d.Title), html.EscapeString(body))
}

func (d corpusDocument) key(kind string) string {
	return "objects/" + string(d.ID) + "/00000000000000000000000000000000." + kind
}

// Один COPY на корпус. В сценарии с RustFS файлы загружаются до транзакции.
func loadCorpus(t *testing.T, tx pgx.Tx, docs []corpusDocument) {
	ctx := t.Context()
	start := time.Now()
	_, err := tx.Exec(ctx, `CREATE TEMP TABLE fixture(seq bigint, id text, title text, url text, md text, html text, mdkey text, htmlkey text,
		blocks jsonb, block_no int[], part_no int[], terms text[], weights text[])`)
	corpusCheck(t, err)
	_, err = tx.CopyFrom(ctx, pgx.Identifier{"fixture"}, strings.Fields("seq id title url md html mdkey htmlkey blocks block_no part_no terms weights"), pgx.CopyFromSlice(len(docs), func(i int) ([]any, error) {
		d := docs[i]
		parts, blocks, err := search.IndexParts(ctx, d.Title, d.md)
		if err != nil {
			return nil, err
		}
		b, p, words, weights := indexColumns(parts, blocks)
		return []any{d.Seq, d.ID, d.Title, d.URL, d.md, d.html(), d.key("md"), d.key("html"), blocks, b, p, words, weights}, nil
	}))
	corpusCheck(t, err)
	_, err = tx.Exec(ctx, `INSERT INTO articles(id,adapter,external_key,url,seq,revision)
		SELECT id,'habr.com',seq::text,url,seq,1 FROM fixture;
		INSERT INTO jobs(operation_id,article_id,finished_at,html_key,html_size,html_sha256,md_key,md_size,md_sha256,metadata,html_confirmed,md_confirmed)
		SELECT id,id,now(),htmlkey,octet_length(html),encode(sha256(convert_to(html,'UTF8')),'hex'),mdkey,octet_length(md),
			encode(sha256(convert_to(md,'UTF8')),'hex'),jsonb_build_object('Title',title,'Author','Ирина','PublishedAt',''),true,true FROM fixture;
		INSERT INTO artifacts(id,article_id,kind,object_key,size,sha256,html_origin)
		SELECT 2*seq,article_id,'md',md_key,md_size,md_sha256,NULL FROM jobs JOIN articles ON id=article_id
		UNION ALL SELECT 2*seq-1,article_id,'html',html_key,html_size,html_sha256,'manual' FROM jobs JOIN articles ON id=article_id;
		INSERT INTO snapshots(id,article_id,operation_id,html_id,md_id,metadata)
		SELECT seq,article_id,operation_id,2*seq-1,2*seq,metadata FROM jobs JOIN articles ON id=article_id;
		UPDATE articles SET current_snapshot_id=seq;
		INSERT INTO search_documents(article_id,snapshot_id,revision,md_sha256,blocks,part_count,author_fold)
		SELECT id,seq,1,md_sha256,blocks,cardinality(terms),'ирина' FROM fixture JOIN jobs ON id=article_id;
		INSERT INTO search_parts(article_id,block_no,part_no,terms)
		SELECT id,b,n,`+weightedTerms+` FROM fixture, unnest(block_no,part_no,terms,weights) p(b,n,words,weight);
		DROP TABLE fixture;
		ANALYZE articles,jobs,snapshots,artifacts,search_documents,search_parts`)
	corpusCheck(t, err)
	var md, size, gin int64
	corpusCheck(t, tx.QueryRow(ctx, `SELECT sum(size),pg_total_relation_size('search_documents')+pg_total_relation_size('search_parts'),
		pg_relation_size('search_terms') FROM artifacts WHERE kind='md'`).Scan(&md, &size, &gin))
	t.Logf("n=%d load=%s md_bytes=%d index_bytes=%d gin_bytes=%d", len(docs), time.Since(start), md, size, gin)
}

func corpusQueries() []string {
	var queries []string
	for _, c := range testcorpus.Cases {
		queries = append(queries, c.Query)
	}
	return append(queries, "CI", "CI CD", "bar", "api", "--dry-run", "v1.2.3", "OR", "из", "сбой",
		"GraphQL", "kube-apiserver", "systemd-resolved", "Go", "Gateway 503", "ёж k s Σ", "Е\u0308", "е",
		`"edge phrase"`, `"x y"`, `"alpha beta"`, "хвост", longTerm, "endlog", "C#", "c")
}

func compareCorpus(t *testing.T, tx pgx.Tx, docs []corpusDocument) {
	ctx := t.Context()
	queries := corpusQueries()
	var full, first, repeat []time.Duration
	var candidates, hits int
	for i, raw := range queries {
		start := time.Now()
		want := make(map[int64]search.Hit)
		for _, d := range docs {
			h, ok, err := search.VerifyEvidence(ctx, raw, d.SearchDocument, d.md)
			corpusCheck(t, err)
			if ok {
				want[d.Seq] = h
			}
		}
		scan := time.Since(start)
		rounds := 1
		if i < len(testcorpus.Cases) {
			full = append(full, scan)
			rounds = 6
			section := testcorpus.Cases[i].Section
			if section == "" && len(want) != 0 || section != "" && (len(want) != 1 || want[int64(i+1)].Section != section) {
				t.Fatalf("%q: нарушена разметка корпуса", raw)
			}
		}
		for round := range rounds {
			start = time.Now()
			count := checkCandidates(t, tx, raw, docs, want)
			elapsed := time.Since(start)
			if round == 0 {
				candidates += count
				hits += len(want)
				t.Logf("q=%.32q go=%s pg=%s candidates=%d hits=%d false=%d", raw, scan, elapsed, count, len(want), count-len(want))
				if rounds > 1 {
					first = append(first, elapsed)
				}
			} else {
				repeat = append(repeat, elapsed)
			}
		}
	}
	t.Logf("queries=%d candidates=%d hits=%d false=%d", len(queries), candidates, hits, candidates-hits)
	for name, times := range map[string][]time.Duration{"go": full, "pg_first": first, "pg_repeat": repeat} {
		slices.Sort(times)
		t.Logf("base=%d %s samples=%d p50=%s p95=%s", len(testcorpus.Cases), name, len(times), times[(len(times)-1)/2], times[(95*len(times)-1)/100])
	}
}

func checkCandidates(t *testing.T, tx pgx.Tx, raw string, docs []corpusDocument, want map[int64]search.Hit) int {
	ctx := t.Context()
	terms, err := search.CandidateTerms(raw)
	corpusCheck(t, err)
	rows, err := tx.Query(ctx, searchCandidatesSQL, terms)
	corpusCheck(t, err)
	defer rows.Close()
	seen := make(map[int64]bool)
	verified := 0
	for rows.Next() {
		var d document
		var blocks []search.ProjectedBlock
		corpusCheck(t, d.scan(rows, &blocks))
		if seen[d.Seq] || d.Seq < 1 || d.Seq > int64(len(docs)) {
			t.Fatalf("%q: повтор или неизвестный seq=%d", raw, d.Seq)
		}
		seen[d.Seq] = true
		ok, err := search.MatchesProjection(raw, d.Title, blocks)
		corpusCheck(t, err)
		if !ok {
			continue
		}
		h, ok, err := search.VerifyEvidence(ctx, raw, d.SearchDocument, docs[d.Seq-1].md)
		corpusCheck(t, err)
		if !ok || !reflect.DeepEqual(h, want[d.Seq]) {
			t.Fatalf("%q: ложное совпадение или неверная цитата seq=%d", raw, d.Seq)
		}
		verified++
	}
	corpusCheck(t, rows.Err())
	if verified != len(want) {
		t.Fatalf("%q: совпадений %d, ожидалось %d", raw, verified, len(want))
	}
	return len(seen)
}
