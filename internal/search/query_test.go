package search

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

func find(t *testing.T, s *store.Store, q string) Results {
	t.Helper()
	r, err := Find(t.Context(), s, url.Values{"q": {q}})
	check(t, err)
	return r
}

func TestLiteralQuery(t *testing.T) {
	s := library(t)
	ctx := t.Context()
	publish(t, s, "1", "Свежесть данных", "CI CD\n\nerror budget\n\nснова\n\nтут")
	sn := publish(t, s, "2", "Тест", "## Проверка результата\n\nCI CD, error budget\n\n"+strings.Repeat("кириллица", 100)+" свежесть   [данных](https://blocked.example/)\n\n```sh\n# CI/CD error_budget\n```\n\nснова тут OR NOT NEAR foo:bar\n\n![рис](https://private.example/)")
	_, err := Rebuild(ctx, s)
	check(t, err)
	for _, q := range []string{"CI/CD", "error_budget", `"снова тут"`, "OR NOT NEAR foo:bar"} {
		r := find(t, s, q)
		if len(r.Hits) != 1 || r.Hits[0].ID != sn.ArticleID || r.Hits[0].Section != "Проверка результата" {
			t.Fatal(q, r)
		}
	}
	for _, q := range []string{"blocked", "example", "private", "Оригинал", "freshness", "бюджет", "свеж", "OR NOT impossible"} {
		if r := find(t, s, q); len(r.Hits) != 0 {
			t.Fatal(q, r)
		}
	}
	r := find(t, s, `"СВЕЖЕСТЬ данных"`)
	if len(r.Hits) != 2 || r.Hits[0].BlockNo != 0 || r.Hits[1].BlockNo != 3 {
		t.Fatal(r)
	}
	h := r.Hits[1]
	marked := ""
	for _, p := range h.Excerpt {
		if p.Mark {
			marked += p.Text
		}
	}
	if !strings.Contains(marked, "свежесть") || !strings.Contains(marked, "данных") {
		t.Fatal(h)
	}
	f, err := Fragment(ctx, s, h.ID, h.SnapshotID, h.BlockNo, MapVersion)
	check(t, err)
	if !strings.Contains(f.Text, "[данных]") || !strings.Contains(f.After, "CI/CD") {
		t.Fatal(f)
	}
	if _, err = Fragment(ctx, s, h.ID, h.SnapshotID, 999, MapVersion); !errors.Is(err, store.ErrNotFound) {
		t.Fatal(err)
	}
	if _, err = Fragment(ctx, s, h.ID, h.SnapshotID+10, 1, MapVersion); !errors.Is(err, store.ErrNotFound) {
		t.Fatal(err)
	}
	if _, err = Fragment(ctx, s, h.ID, h.SnapshotID, 1, "0"); !errors.Is(err, ErrChanged) {
		t.Fatal(err)
	}
	publish(t, s, "2", "Тест", "другая редакция")
	if _, err = Fragment(ctx, s, h.ID, h.SnapshotID, h.BlockNo, MapVersion); !errors.Is(err, ErrChanged) {
		t.Fatal(err)
	}
}

func TestQueryValidation(t *testing.T) {
	check(t, ValidateQuery(url.Values{}))
	check(t, ValidateQuery(url.Values{"site": {"other.test"}}))
	for _, site := range []string{"Other.test", "other.test/", "other.test:443", "*.test", "127.0.0.1"} {
		if err := ValidateQuery(url.Values{"site": {site}}); !errors.Is(err, store.ErrInvalid) {
			t.Fatal(site, err)
		}
	}
	s := library(t)
	for _, q := range []string{`"`, `""`, `- *`, `()`, strings.Repeat("а ", 17), strings.Repeat("а", 513)} {
		if _, err := Find(t.Context(), s, url.Values{"q": {q}}); !errors.Is(err, store.ErrInvalid) {
			t.Fatal(q, err)
		}
	}
	for _, qs := range []string{"generation=wrong", "page=0", "page=1001", "size=9", "sort=sql", "site=other", "subscription_id=-1", "published_to=2026-02-29", "published_from=2026-01-02&published_to=2026-01-01", "q=a&q=b", "back=//example.com"} {
		v, err := url.ParseQuery(qs)
		check(t, err)
		if _, err = Find(t.Context(), s, v); !errors.Is(err, store.ErrInvalid) {
			t.Fatal(qs, err)
		}
	}
}

func TestFindSite(t *testing.T) {
	s := library(t)
	ctx := t.Context()
	_, err := s.Writer.Exec(`INSERT INTO feeds(url) VALUES('https://other.test/rss')`)
	check(t, err)
	v := url.Values{"site": {"other.test"}}
	if _, err = Find(ctx, s, v); !errors.Is(err, store.ErrInvalid) {
		t.Fatal("сайт только из ленты, индекс не построен", err)
	}
	_, err = Rebuild(ctx, s)
	check(t, err)
	for _, site := range source.Domains() {
		r, err := Find(ctx, s, url.Values{"site": {site}})
		if err != nil || len(r.Sites) != 1 || r.Sites[0] != site {
			t.Fatal(site, r.Sites, err)
		}
	}
	publish(t, s, "1", "Документ", "совпадение")
	_, err = Rebuild(ctx, s)
	check(t, err)
	addr, err := source.Resolve("https://other.test/post")
	check(t, err)
	_, _, err = s.AddArticle(ctx, addr, 1)
	check(t, err)
	v.Set("q", "совпадение")
	r, err := Find(ctx, s, v)
	if err != nil || len(r.Sites) != 2 || len(r.Hits) != 0 {
		t.Fatal("статья без Markdown", r, err)
	}
	_, err = s.Writer.Exec(`DELETE FROM articles WHERE id=?`, addr.ArticleID())
	check(t, err)
	if _, err = Find(ctx, s, v); !errors.Is(err, store.ErrInvalid) {
		t.Fatal("удалена последняя статья сайта", err)
	}
}

func TestFiltersAfterIndexing(t *testing.T) {
	s := library(t)
	ctx := t.Context()
	var file string
	for i := 1; i <= 76; i++ {
		sn := publish(t, s, fmt.Sprint(i), "Текст", "data freshness")
		if i == 65 {
			file = filepath.Join(s.Dir, sn.MD.Key)
		}
	}
	_, err := s.Writer.Exec(`UPDATE articles SET published_at='2024-12-31T23:59:59-05:00' WHERE seq>64`)
	check(t, err)
	_, err = Rebuild(ctx, s)
	check(t, err)
	check(t, os.WriteFile(file, []byte("broken"), 0600))
	_, err = s.Writer.Exec(`INSERT INTO sources(name,home_url) VALUES('Блог','https://example.com/');
 INSERT INTO feeds(url) VALUES('https://example.com/rss');
 INSERT INTO subscriptions(source_id,feed_id,state) VALUES(1,1,'retired');
 INSERT INTO discoveries(identity,url,first_seen_at,last_seen_at,article_id) SELECT 'article:'||adapter||':'||external_key,url,1,1,id FROM articles WHERE seq>64;
 INSERT INTO feed_keys SELECT 1,CAST(discovery_id AS TEXT),identity FROM discoveries; INSERT INTO discovery_origins SELECT discovery_id,1,1,CAST(discovery_id AS TEXT),1,1 FROM discoveries`)
	check(t, err)
	v := url.Values{"q": {"data freshness"}, "subscription_id": {"1"}, "author": {"ирина"}, "size": {"10"}}
	r, err := Find(ctx, s, v)
	check(t, err)
	if len(r.Hits) != 10 || !r.More || !r.Skipped || r.Hits[0].Seq != 66 {
		t.Fatal(r)
	}
	v.Set("page", "2")
	v.Set("generation", r.Generation)
	r, err = Find(ctx, s, v)
	check(t, err)
	if len(r.Hits) != 1 || r.Hits[0].Seq != 76 || r.More {
		t.Fatal(r)
	}
	_, err = Rebuild(ctx, s)
	if err == nil {
		t.Fatal("partial rebuild")
	}
	r, err = Find(ctx, s, v)
	check(t, err)
	if !r.Changed {
		t.Fatal(r)
	}
	v = url.Values{"q": {"data"}, "published_from": {"2024-12-31"}, "published_to": {"2024-12-31"}}
	r, err = Find(ctx, s, v)
	check(t, err)
	if len(r.Hits) != 11 {
		t.Fatal(r)
	}
}

func TestEvidenceRuneRanges(t *testing.T) {
	s := library(t)
	ctx := t.Context()
	sn := publish(t, s, "44", "Тест", "## Щука\n\n- Пример error\\_budget\n\n```\nfoo   bar\n```\n\nПробелы   здесь")
	_, err := Rebuild(ctx, s)
	check(t, err)
	r := find(t, s, "error_budget")
	if len(r.Hits) != 1 {
		t.Fatal(r)
	}
	raw, err := os.ReadFile(filepath.Join(s.Dir, sn.MD.Key))
	check(t, err)
	var text string
	for _, p := range r.Hits[0].Excerpt {
		if p.Mark {
			text = string([]rune(string(raw))[p.Start:p.End])
		}
	}
	if text != `error\_budget` {
		t.Fatal(text)
	}
	for q, count := range map[string]int{`"Пробелы здесь"`: 1, `"foo bar"`: 0, `"foo   bar"`: 1} {
		if r := find(t, s, q); len(r.Hits) != count {
			t.Fatal(q, r)
		}
	}
}
