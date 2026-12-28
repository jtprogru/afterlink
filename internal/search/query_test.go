package search

import (
	"errors"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
	"github.com/jtprogru/afterlink/internal/testcorpus"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestLiteralQuery(t *testing.T) {
	ctx := t.Context()
	first := store.SearchDocument{Title: "Свежесть данных", SnapshotID: 1}
	second := store.SearchDocument{Title: "Тест", SnapshotID: 2}
	plain := pgHeader + "CI CD\n\nerror budget\n\nснова\n\nтут"
	md := pgHeader + "## Проверка результата\n\nCI CD, error budget\n\n" + strings.Repeat("кириллица", 100) + " свежесть   [данных](https://blocked.example/)\n\n```sh\n# CI/CD error_budget\n```\n\nснова тут OR NOT NEAR foo:bar\n\n![рис](https://private.example/)"
	for _, q := range []string{"CI/CD", "error_budget", `"снова тут"`, "OR NOT NEAR foo:bar"} {
		if _, ok, err := VerifyEvidence(ctx, q, first, plain); err != nil || ok {
			t.Fatal("ложное совпадение", q, err)
		}
		h, ok, err := VerifyEvidence(ctx, q, second, md)
		if err != nil || !ok || h.SnapshotID != second.SnapshotID || h.Section != "Проверка результата" {
			t.Fatal(q, h, err)
		}
	}
	for _, q := range []string{"blocked", "example", "private", "Оригинал", "freshness", "бюджет", "свеж", "OR NOT impossible"} {
		if h, ok, err := VerifyEvidence(ctx, q, second, md); err != nil || ok {
			t.Fatal(q, h, err)
		}
	}
	const phrase = `"СВЕЖЕСТЬ данных"`
	if h, ok, err := VerifyEvidence(ctx, phrase, first, plain); err != nil || !ok || h.BlockNo != 0 {
		t.Fatal(h, err)
	}
	h, ok, err := VerifyEvidence(ctx, phrase, second, md)
	if err != nil || !ok || h.BlockNo != 3 {
		t.Fatal(h, err)
	}
	marked := ""
	for _, p := range h.Excerpt {
		if p.Mark {
			marked += p.Text
		}
	}
	if !strings.Contains(marked, "свежесть") || !strings.Contains(marked, "данных") {
		t.Fatal(h)
	}
	_, blocks, err := IndexParts(ctx, second.Title, md)
	check(t, err)
	f, err := VerifyFragment(ctx, second, md, h.BlockNo, blocks[h.BlockNo-1])
	if err != nil || !strings.Contains(f.Text, "[данных]") || !strings.Contains(f.After, "CI/CD") {
		t.Fatal(f, err)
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
	for _, q := range []string{`"`, `""`, `- *`, `()`, strings.Repeat("а ", 17), strings.Repeat("а", 513)} {
		if err := ValidateQuery(url.Values{"q": {q}}); !errors.Is(err, store.ErrInvalid) {
			t.Fatal(q, err)
		}
	}
	for _, qs := range []string{"generation=wrong", "page=0", "page=1001", "size=9", "sort=sql", "site=other", "subscription_id=-1", "published_to=2026-02-29", "published_from=2026-01-02&published_to=2026-01-01", "q=a&q=b", "back=//example.com"} {
		v, err := url.ParseQuery(qs)
		check(t, err)
		if err = ValidateQuery(v); !errors.Is(err, store.ErrInvalid) {
			t.Fatal(qs, err)
		}
	}
}

func TestFindSite(t *testing.T) {
	for _, site := range append(source.Domains(), "") {
		var r Results
		q, err := ParseQuery(url.Values{"site": {site}}, &r)
		check(t, err)
		check(t, q.IncludeSite(&r, nil))
		if site == "" && len(r.Sites) != 0 || site != "" && !slices.Equal(r.Sites, []string{site}) {
			t.Fatal(site, r.Sites)
		}
	}
	const site = "other.test"
	q, err := ParseQuery(url.Values{"site": {site}}, &Results{})
	check(t, err)
	for _, tc := range []struct {
		found       bool
		cause, want error
	}{
		{false, nil, store.ErrInvalid}, {true, nil, nil}, {false, store.ErrConflict, store.ErrConflict},
	} {
		r := Results{Sites: []string{"habr.com"}}
		calls := 0
		err := q.IncludeSite(&r, func(host string) (bool, error) {
			calls++
			if host != site {
				t.Fatal(host)
			}
			return tc.found, tc.cause
		})
		want := []string{"habr.com"}
		if tc.found {
			want = append(want, site)
		}
		if !errors.Is(err, tc.want) || calls != 1 || !slices.Equal(r.Sites, want) {
			t.Fatal(r.Sites, calls, err)
		}
	}
}

func TestFiltersAfterIndexing(t *testing.T) {
	v := url.Values{"q": {"data freshness"}, "subscription_id": {"1"}, "author": {"ирина"}, "size": {"10"}, "published_from": {"2024-12-31"}, "published_to": {"2024-12-31"}}
	page := func(generation string) Results {
		t.Helper()
		var r Results
		r.Generation = generation
		q, err := ParseQuery(v, &r)
		check(t, err)
		if r.Size != 10 || !q.MatchesAuthor(" Ирина ") || q.MatchesAuthor("Ира") {
			t.Fatal(r, q)
		}
		r.BindGeneration(v)
		return r
	}
	first := page("index")
	v.Set("page", "2")
	v.Set("generation", first.Generation)
	if r := page("index"); r.Changed || r.Page != 2 || r.Generation != first.Generation {
		t.Fatal(r)
	}
	if !page("rebuilt").Changed {
		t.Fatal("не замечена пересборка")
	}
	for _, filter := range []string{"subscription_id", "published_from", "published_to", "q"} {
		value := v.Get(filter)
		v.Del(filter)
		if !page("index").Changed {
			t.Fatal("не замечена смена фильтра", filter)
		}
		v.Set(filter, value)
	}
}

func TestEvidenceRuneRanges(t *testing.T) {
	md := pgHeader + "## Щука\n\n- Пример error\\_budget\n\n```\nfoo   bar\n```\n\nПробелы   здесь"
	d := store.SearchDocument{Title: "Тест"}
	h, ok, err := VerifyEvidence(t.Context(), "error_budget", d, md)
	if err != nil || !ok {
		t.Fatal(h, err)
	}
	var text string
	for _, p := range h.Excerpt {
		if p.Mark {
			text = string([]rune(md)[p.Start:p.End])
		}
	}
	if text != `error\_budget` {
		t.Fatal(text)
	}
	for q, want := range map[string]bool{`"Пробелы здесь"`: true, `"foo bar"`: false, `"foo   bar"`: true} {
		if _, ok, err := VerifyEvidence(t.Context(), q, d, md); err != nil || ok != want {
			t.Fatal(q, ok, err)
		}
	}
}

func TestCorpusEvidence(t *testing.T) {
	for i := 1; i <= len(testcorpus.Cases); i++ {
		title, body := testcorpus.Article(i)
		d := store.SearchDocument{Title: title, SnapshotID: int64(i)}
		md := pgHeader + body
		_, blocks, err := IndexParts(t.Context(), title, md)
		check(t, err)
		for j, tc := range testcorpus.Cases {
			want := j+1 == i && tc.Section != ""
			match, err := MatchesProjection(tc.Query, title, blocks)
			check(t, err)
			h, ok, err := VerifyEvidence(t.Context(), tc.Query, d, md)
			if err != nil || match != want || ok != want || ok && (h.SnapshotID != d.SnapshotID || h.Section != tc.Section) {
				t.Fatalf("документ %d, %q: проекция=%t, текст=%t, раздел=%q, %v", i, tc.Query, match, ok, h.Section, err)
			}
		}
	}
}
