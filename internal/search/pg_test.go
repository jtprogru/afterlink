package search

import (
	"errors"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jtprogru/afterlink/internal/article"
	"github.com/jtprogru/afterlink/internal/store"
)

const pgHeader = "# Шапка\n\n[Оригинал](https://hidden.example/)\n\nСложность: неизвестна" + article.HeaderBoundary

func TestCandidateTerms(t *testing.T) {
	terms, err := CandidateTerms(`CI/CD ci-cd C++ "error_budget OR"`)
	check(t, err)
	if len(terms) != 6 {
		t.Fatal(terms)
	}
	valid := regexp.MustCompile(`^x[0-9a-f]{64}$`)
	for i, word := range []string{"ci", "CD", "c", "error", "budget", "or"} {
		single, err := CandidateTerms(word)
		check(t, err)
		if !valid.MatchString(terms[i]) || !slices.Equal(single, terms[i:i+1]) {
			t.Fatalf("%q: %v, %v", word, single, terms)
		}
	}
}

func TestIndexParts(t *testing.T) {
	ctx := t.Context()
	d := store.SearchDocument{Title: "HTTP", SnapshotID: 7}
	md := pgHeader + "## Ответ\n\n```sh\n" + strings.Repeat("x ", 199) + "disk pressure\n```\n\n[429](https://hidden.example/)"
	parts, _, err := IndexParts(ctx, d.Title, md)
	check(t, err)
	if len(parts) != 5 {
		t.Fatalf("частей: %d", len(parts))
	}
	for i, want := range [][3]int{{0, 1, 1}, {1, 1, 1}, {2, 1, 200}, {2, 2, 1}, {3, 1, 1}} {
		p := parts[i]
		words := p.Words()
		if [3]int{p.Block, p.Number, len(strings.Fields(words))} != want || len(words) > 32<<10 {
			t.Fatalf("часть %d: %+v", i, p)
		}
	}
	for raw, block := range map[string]int{"http": 0, `HTTP "disk pressure" 429`: 2, "429": 3} {
		h, ok, err := VerifyEvidence(ctx, raw, d, md)
		check(t, err)
		if !ok || h.SnapshotID != d.SnapshotID || h.BlockNo != block || (len(h.Excerpt) == 0) != (block == 0) {
			t.Fatalf("%q: %+v", raw, h)
		}
	}
}

func TestLargeIndexParts(t *testing.T) {
	md := pgHeader + "```\n" + strings.Repeat("a ", 1100000) + "конец\n```"
	parts, blocks, err := IndexParts(t.Context(), "", md)
	check(t, err)
	if len(blocks) != 1 || len(parts) != 5501 || parts[5500].Number != 5501 || parts[5500].Words() != pgLexeme("конец") {
		t.Fatal("потерян хвост большого блока", len(parts), len(blocks))
	}
}

func TestVerifyEvidenceCandidateCoverage(t *testing.T) {
	ctx := t.Context()
	long := strings.Repeat("𐐀", 512)
	for _, tc := range []struct {
		raw, body string
		match     bool
	}{
		{"CI", "CI/CD", true}, {"CI CD", "CI/CD", true}, {"CI/CD", "CI CD", false},
		{"CI-CD", "ci-cd", true}, {"CI-CD", "CI/CD", false}, {"api bar", "api.example.com foo/bar", true},
		{"C", "C++", true}, {"C++", "C++17", true}, {"C++", "C#", false},
		{"error_budget", "error budget", false}, {"OR NOT NEAR foo:bar", "or not near foo:bar", true},
		{"ЁЖ k s Σ", "ёж K ſ ς", true}, {"Е\u0308", "е\u0308", true}, {"е", "е\u0308", false},
		{long, strings.ToLower(long), true}, {"HTTP 429", "HTTP\n\n429", true}, {" ", "текст", false},
		{`"disk pressure"`, "disk   pressure", true}, {`"disk pressure"`, "disk\n\npressure", false},
		{`"disk pressure"`, "```\ndisk   pressure\n```", false}, {"hidden", "[видно](https://hidden.example/)", false},
	} {
		md := pgHeader + tc.body
		_, ok, err := VerifyEvidence(ctx, tc.raw, store.SearchDocument{}, md)
		check(t, err)
		if ok != tc.match {
			t.Errorf("%q: совпадение=%t", tc.raw, ok)
		}
		parts, blocks, err := IndexParts(ctx, "", md)
		check(t, err)
		if match, err := MatchesProjection(tc.raw, "", blocks); err != nil || match != ok {
			t.Fatalf("projection %q: %v %v", tc.raw, match, err)
		}
		if !ok {
			continue
		}
		var words []string
		for _, p := range parts {
			words = append(words, strings.Fields(p.Words())...)
		}
		terms, err := CandidateTerms(tc.raw)
		check(t, err)
		if len(terms) == 0 {
			t.Errorf("%q: нет термов", tc.raw)
		}
		for _, term := range terms {
			if !slices.Contains(words, term) {
				t.Errorf("%q: в индексе нет %s", tc.raw, term)
			}
		}
	}
}

func TestVerifyEvidenceValidation(t *testing.T) {
	ctx := t.Context()
	for _, raw := range []string{`"слово`, "-", strings.Repeat("а ", 17), strings.Repeat("а", 513)} {
		if _, err := CandidateTerms(raw); !errors.Is(err, store.ErrInvalid) {
			t.Fatal(raw, err)
		}
		if _, _, err := VerifyEvidence(ctx, raw, store.SearchDocument{}, pgHeader+"текст"); !errors.Is(err, store.ErrInvalid) {
			t.Fatal(raw, err)
		}
	}
	if _, _, err := IndexParts(ctx, "текст", "без шапки"); !errors.Is(err, ErrFile) {
		t.Fatal(err)
	}
	if _, _, err := VerifyEvidence(ctx, "текст", store.SearchDocument{}, "без шапки"); !errors.Is(err, ErrFile) {
		t.Fatal(err)
	}
}

func TestVerifyFragment(t *testing.T) {
	ctx := t.Context()
	d := store.SearchDocument{Title: "Название", SnapshotID: 8}
	md := pgHeader + "## Раздел\n\n[Текст](https://hidden.example/)\n\nПосле"
	_, blocks, err := IndexParts(ctx, d.Title, md)
	check(t, err)
	e, err := VerifyFragment(ctx, d, md, 2, blocks[1])
	check(t, err)
	if e.Title != d.Title || e.SnapshotID != d.SnapshotID || e.Section != "Раздел" || e.Before != "## Раздел" || e.After != "После" || e.Text != "[Текст](https://hidden.example/)" {
		t.Fatal(e)
	}
	for _, n := range []int{0, 1, 4} {
		if e, err := VerifyFragment(ctx, d, md, n, blocks[1]); !errors.Is(err, ErrFile) || e.Text != "" {
			t.Fatal(n, e, err)
		}
	}
	blocks[1].Text = "Подмена"
	if e, err := VerifyFragment(ctx, d, md, 2, blocks[1]); !errors.Is(err, ErrFile) || e.Text != "" {
		t.Fatal(e, err)
	}
}
