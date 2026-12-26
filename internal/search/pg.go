package search

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/url"
	"strings"
	"unicode"

	"github.com/jtprogru/afterlink/internal/store"
)

// Part — порция слов одного блока для to_tsvector. Блок 0 — название.
type Part struct {
	Block, Number int
	text          string
}

// Words разворачивает только запрошенную часть: до 200 × 66 байт с пробелами.
func (p Part) Words() string {
	var words strings.Builder
	for s := range strings.FieldsFuncSeq(p.text, pgSeparator) {
		if words.Len() > 0 {
			words.WriteByte(' ')
		}
		words.WriteString(pgLexeme(s))
	}
	return words.String()
}

func pgSeparator(r rune) bool { return !word(r) }

// Минимум цикла SimpleFold совпадает для всех вариантов регистра Go (?i).
// ASCII-хеш не зависит от локали PostgreSQL и длины исходного слова.
func pgLexeme(s string) string {
	canonical := strings.Map(func(r rune) rune {
		first := r
		for next := unicode.SimpleFold(r); next != r; next = unicode.SimpleFold(next) {
			first = min(first, next)
		}
		return first
	}, s)
	return fmt.Sprintf("x%x", sha256.Sum256([]byte(canonical)))
}

// ProjectedBlock stores visible text, not the Markdown source or hidden link targets.
type ProjectedBlock struct {
	Text, Kind, Section string
	Start, End          int
}

// IndexParts сохраняет номера смысловых блоков независимо от размера частей.
func IndexParts(ctx context.Context, title, markdown string) ([]Part, []ProjectedBlock, error) {
	blocks, err := extract(ctx, markdown)
	if err != nil {
		return nil, nil, err
	}
	projection := make([]ProjectedBlock, len(blocks))
	var parts []Part
	for i := 0; i <= len(blocks); i++ {
		text := title
		if i > 0 {
			b := blocks[i-1]
			projection[i-1] = b.projection()
			text = b.text
		}
		start, n, number := 0, 0, 1
		inside := false
		for pos, r := range text {
			if !word(r) {
				inside = false
				continue
			}
			if inside {
				continue
			}
			inside = true
			if err := ctx.Err(); err != nil {
				return nil, nil, err
			}
			if n == 200 {
				parts = append(parts, Part{Block: i, Number: number, text: text[start:pos]})
				start, n, number = pos, 0, number+1
			}
			n++
		}
		if n > 0 {
			parts = append(parts, Part{Block: i, Number: number, text: text[start:]})
		}
	}
	return parts, projection, nil
}

// MatchesProjection rejects false candidates before opening a blob. Only the
// original verified Markdown can provide the final excerpt and source offsets.
func MatchesProjection(raw, title string, blocks []ProjectedBlock) (bool, error) {
	var r Results
	q, err := ParseQuery(url.Values{"q": {raw}}, &r)
	if err != nil || r.Empty {
		return false, err
	}
	return q.MatchesProjection(title, blocks), nil
}

func (q Query) MatchesProjection(title string, blocks []ProjectedBlock) bool {
	found := make([]bool, len(q.conditions))
	q.matches(title, false, found)
	for _, b := range blocks {
		q.matches(b.Text, b.Kind == "code", found)
	}
	for _, ok := range found {
		if !ok {
			return false
		}
	}
	return len(found) > 0
}

// CandidateTerms возвращает уникальные лексемы для пересечения по документу.
func CandidateTerms(raw string) ([]string, error) {
	if err := ValidateQuery(url.Values{"q": {raw}}); err != nil {
		return nil, err
	}
	// Кавычки и пробелы разделяют слова и в условиях, и внутри фраз.
	var terms []string
	seen := make(map[string]bool)
	for s := range strings.FieldsFuncSeq(raw, pgSeparator) {
		term := pgLexeme(s)
		if !seen[term] {
			terms = append(terms, term)
			seen[term] = true
		}
	}
	return terms, nil
}

// VerifyEvidence проверяет исходный запрос на полном тексте, а не на частях индекса.
func VerifyEvidence(ctx context.Context, raw string, d store.SearchDocument, markdown string) (Hit, bool, error) {
	var r Results
	q, err := ParseQuery(url.Values{"q": {raw}}, &r)
	if err != nil {
		return Hit{}, false, err
	}
	return q.VerifyEvidence(ctx, d, markdown)
}

func (q Query) VerifyEvidence(ctx context.Context, d store.SearchDocument, markdown string) (Hit, bool, error) {
	if len(q.conditions) == 0 {
		return Hit{}, false, nil
	}
	blocks, err := extract(ctx, markdown)
	if err != nil {
		return Hit{}, false, err
	}
	hit, ok := q.evidence(d, blocks)
	return hit, ok, nil
}

func (b block) projection() ProjectedBlock {
	return ProjectedBlock{b.text, b.kind, b.section, b.start, b.end}
}

// VerifyFragment сверяет блок проекции с проверенным Markdown, включая его координаты.
func VerifyFragment(ctx context.Context, d store.SearchDocument, markdown string, number int, expected ProjectedBlock) (Evidence, error) {
	blocks, err := extract(ctx, markdown)
	if err != nil {
		return Evidence{}, err
	}
	if number < 1 || number > len(blocks) || blocks[number-1].projection() != expected {
		return Evidence{}, ErrFile
	}
	return fragmentEvidence(d, blocks, number), nil
}
