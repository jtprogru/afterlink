package search

import (
	"crypto/sha256"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
	"golang.org/x/text/cases"
)

type Segment struct {
	Text       string
	Mark       bool
	Start, End int // half-open source rune range; zero for ellipses
}

type Hit struct {
	ID                                             source.ArticleID
	Seq, SnapshotID                                int64
	Title, Site, Author, PublishedAt, URL, Origins string
	Section                                        string
	BlockNo                                        int
	Excerpt                                        []Segment
	Subscriptions                                  []store.LibrarySubscription
}

type Results struct {
	Coverage
	Hits                                      []Hit
	Sites                                     []string
	Subscriptions                             []store.LibrarySubscription
	Page, Size                                int
	Empty, Skipped, Incomplete, More, Changed bool
}

type condition struct{ prose, code *regexp.Regexp }

type Query struct {
	site, author string
	conditions   []condition
}

func word(r rune) bool { return unicode.IsLetter(r) || unicode.IsNumber(r) || unicode.IsMark(r) }

func FoldAuthor(s string) string { return cases.Fold().String(strings.TrimSpace(s)) }

// ValidateQuery applies the same grammar to return URLs without opening the index.
func ValidateQuery(v url.Values) error {
	_, err := ParseQuery(v, &Results{})
	return err
}

func ParseQuery(v url.Values, r *Results) (Query, error) {
	q := Query{site: v.Get("site"), author: FoldAuthor(v.Get("author"))}
	r.Page = 1
	r.Size = 25
	for key, vals := range v {
		if len(vals) != 1 || !utf8.ValidString(vals[0]) || strings.ContainsAny(vals[0], "\x00\r\n") {
			return q, store.ErrInvalid
		}
		s := vals[0]
		switch key {
		case "q":
		case "generation":
			if len(s) != sha256.Size*2 || strings.Trim(s, "0123456789abcdef") != "" {
				return q, store.ErrInvalid
			}
		case "author":
			if utf8.RuneCountInString(s) > 512 {
				return q, store.ErrInvalid
			}
		case "page":
			n, err := strconv.ParseUint(s, 10, 16)
			if err != nil || n < 1 || n > 1000 {
				return q, store.ErrInvalid
			}
			r.Page = int(n)
		case "size":
			if s != "10" && s != "25" && s != "50" {
				return q, store.ErrInvalid
			}
			r.Size, _ = strconv.Atoi(s)
		case "site":
			if s != "" && !source.PublicHost(s) {
				return q, store.ErrInvalid
			}
		case "subscription_id":
			if s != "" {
				n, err := strconv.ParseUint(s, 10, 63)
				if err != nil || n == 0 {
					return q, store.ErrInvalid
				}
			}
		case "published_from", "published_to":
			if s != "" {
				d, err := time.Parse(time.DateOnly, s)
				if err != nil || d.Year() == 0 {
					return q, store.ErrInvalid
				}
			}
		default:
			return q, store.ErrInvalid
		}
	}
	text := v.Get("q")
	if to := v.Get("published_to"); to != "" && v.Get("published_from") > to || utf8.RuneCountInString(text) > 512 {
		return q, store.ErrInvalid
	}
	parts := strings.Split(strings.TrimSpace(text), `"`)
	if len(parts)%2 == 0 {
		return q, store.ErrInvalid
	}
	for i, part := range parts {
		words := strings.Fields(part)
		if i%2 == 1 {
			words = []string{strings.TrimSpace(part)}
		}
		for _, term := range words {
			if len(q.conditions) == 16 || strings.IndexFunc(term, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsNumber(r) }) < 0 {
				return q, store.ErrInvalid
			}
			pattern := strings.Join(strings.Fields(regexp.QuoteMeta(term)), `[\s\p{Z}]+`)
			re, err := regexp.Compile(`(?i)` + pattern)
			if err != nil {
				return q, store.ErrInvalid
			}
			code := re
			if strings.ContainsAny(term, " \t") {
				code, err = regexp.Compile(`(?i)` + regexp.QuoteMeta(term))
				if err != nil {
					return q, store.ErrInvalid
				}
			}
			q.conditions = append(q.conditions, condition{re, code})
		}
	}
	r.Empty = len(q.conditions) == 0
	return q, nil
}

// A page link describes both the criteria and the generation that produced it.
func (r *Results) BindGeneration(v url.Values) {
	filters := url.Values{}
	for k, x := range v {
		if k != "page" && k != "generation" {
			filters[k] = x
		}
	}
	r.Generation = fmt.Sprintf("%x", sha256.Sum256([]byte(r.Generation+"\n"+filters.Encode())))
	r.Changed = v.Has("generation") && r.Generation != v.Get("generation")
}

// IncludeSite проверяет сайт по всей библиотеке, независимо от лимита подсказок.
func (q Query) IncludeSite(r *Results, exists func(string) (bool, error)) error {
	if q.site == "" {
		return nil
	}
	if !slices.Contains(source.Domains(), q.site) {
		ok, err := exists(q.site)
		if err != nil {
			return err
		}
		if !ok {
			return store.ErrInvalid
		}
	}
	if !slices.Contains(r.Sites, q.site) {
		r.Sites = append(r.Sites, q.site)
	}
	return nil
}

func (q Query) MatchesAuthor(author string) bool {
	return q.author == "" || FoldAuthor(author) == q.author
}

type span struct{ start, end int }

// FTS supplies candidates only. Check punctuation, Unicode boundaries and every
// phrase against one projected block at a time, never across its neighbours.
func (q Query) matches(text string, code bool, found []bool) []span {
	var matches []span
	for i, c := range q.conditions {
		re := c.prose
		if code {
			re = c.code
		}
		for pos := 0; pos < len(text); {
			loc := re.FindStringIndex(text[pos:])
			if loc == nil {
				break
			}
			start, end := pos+loc[0], pos+loc[1]
			prev, _ := utf8.DecodeLastRuneInString(text[:start])
			next, _ := utf8.DecodeRuneInString(text[end:])
			first, size := utf8.DecodeRuneInString(text[start:])
			last, _ := utf8.DecodeLastRuneInString(text[:end])
			if word(first) && word(prev) || word(last) && word(next) {
				pos = start + size
				continue
			}
			found[i] = true
			matches = append(matches, span{start, end})
			break
		}
	}
	return matches
}

func (q Query) evidence(d store.SearchDocument, blocks []block) (Hit, bool) {
	h := Hit{ID: d.ID, Seq: d.Seq, SnapshotID: d.SnapshotID, Title: d.Title, Site: d.Site, Author: d.Author, PublishedAt: d.PublishedAt, URL: d.URL}
	found := make([]bool, len(q.conditions))
	q.matches(d.Title, false, found)
	var best []span
	for i, b := range blocks {
		matches := q.matches(b.text, b.kind == "code", found)
		if len(matches) > len(best) {
			best = matches
			h.BlockNo = i + 1
			h.Section = b.section
		}
		if len(best) == len(found) {
			break
		}
	}
	if slices.Contains(found, false) {
		return Hit{}, false
	}
	if h.BlockNo != 0 {
		h.Excerpt = excerpt(blocks[h.BlockNo-1], best)
	}
	return h, true
}

func excerpt(b block, matches []span) []Segment {
	slices.SortFunc(matches, func(a, b span) int { return a.start - b.start })
	for i, m := range matches {
		start := utf8.RuneCountInString(b.text[:m.start])
		matches[i] = span{start, start + utf8.RuneCountInString(b.text[m.start:m.end])}
	}
	from := max(0, matches[0].start-90)
	total := utf8.RuneCountInString(b.text)
	to := min(total, from+700, max(from+260, matches[0].end+90))
	_, positions := b.project(from, to)
	var text []rune
	i := 0
	for _, r := range b.text {
		if i == to {
			break
		}
		if i >= from {
			text = append(text, r)
		}
		i++
	}
	var parts []Segment
	start, end := from, to
	if start > 0 {
		parts = append(parts, Segment{Text: "…"})
	}
	emit := func(limit int, mark bool) {
		if limit <= start {
			return
		}
		a, z := start-from, limit-from
		parts = append(parts, Segment{Text: string(text[a:z]), Mark: mark, Start: positions[a].start, End: positions[z-1].end})
		start = limit
	}
	for _, m := range matches {
		if m.start >= end {
			break
		}
		emit(m.start, false)
		emit(min(m.end, end), true)
	}
	emit(end, false)
	if total > to {
		parts = append(parts, Segment{Text: "…"})
	}
	return parts
}
