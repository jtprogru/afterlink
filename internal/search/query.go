package search

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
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
	match, site, author, from, to string
	subscription                  int64
	conditions                    []condition
}

func literal(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }

func word(r rune) bool { return unicode.IsLetter(r) || unicode.IsNumber(r) || unicode.IsMark(r) }

func FoldAuthor(s string) string { return cases.Fold().String(strings.TrimSpace(s)) }

// ValidateQuery applies the same grammar to return URLs without opening the index.
func ValidateQuery(v url.Values) error {
	_, err := ParseQuery(v, &Results{})
	return err
}

func ParseQuery(v url.Values, r *Results) (Query, error) {
	q := Query{site: v.Get("site"), author: FoldAuthor(v.Get("author")), from: v.Get("published_from"), to: v.Get("published_to")}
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
				q.subscription = int64(n)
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
	if q.to != "" && q.from > q.to || utf8.RuneCountInString(text) > 512 {
		return q, store.ErrInvalid
	}
	parts := strings.Split(strings.TrimSpace(text), `"`)
	if len(parts)%2 == 0 {
		return q, store.ErrInvalid
	}
	var literals []string
	for i, part := range parts {
		words := strings.Fields(part)
		if i%2 == 1 {
			words = []string{strings.TrimSpace(part)}
		}
		for _, term := range words {
			if len(literals) == 16 || strings.IndexFunc(term, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsNumber(r) }) < 0 {
				return q, store.ErrInvalid
			}
			literals = append(literals, literal(term))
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
	q.match = strings.Join(literals, " AND ")
	r.Empty = q.match == ""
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

func (q Query) sites(ctx context.Context, db *sql.DB, r *Results) error {
	rows, err := db.QueryContext(ctx, `SELECT DISTINCT adapter FROM articles ORDER BY adapter LIMIT 100`)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var site string
		if err := rows.Scan(&site); err != nil {
			return err
		}
		r.Sites = append(r.Sites, site)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	return q.IncludeSite(r, func(site string) (bool, error) {
		var found bool
		err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM articles WHERE adapter=?)`, site).Scan(&found)
		return found, err
	})
}

func Find(ctx context.Context, s *store.Store, v url.Values) (Results, error) {
	var r Results
	q, err := ParseQuery(v, &r)
	if err != nil {
		return r, err
	}
	budget, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	if err := q.sites(budget, s.DB, &r); err != nil {
		return r, safeError(err)
	}
	err = readIndex(budget, s, func(tx *sql.Tx) error {
		var err error
		r.Coverage, err = coverage(budget, tx)
		if err != nil {
			return err
		}
		r.BindGeneration(v)
		if r.Empty || r.Changed || r.Documents == 0 {
			return nil
		}
		return q.collect(budget, s, tx, &r)
	})
	if ctx.Err() == nil && errors.Is(budget.Err(), context.DeadlineExceeded) {
		if r.Completed == 0 {
			return r, ErrBusy
		}
		r.Incomplete = true
		return r, nil
	}
	return r, safeError(err)
}

const candidatesSQL = `SELECT ` + fields + ` FROM documents_fts JOIN documents d ON d.seq=documents_fts.rowid
 WHERE documents_fts MATCH ? AND (?='' OR d.site=?)
 AND (?='' OR substr(d.published_at,1,10)>=?) AND (?='' OR (d.published_at!='' AND substr(d.published_at,1,10)<=?))
 ORDER BY bm25(documents_fts,8.0,3.0,1.0),d.seq`

func (q Query) MatchesAuthor(author string) bool {
	return q.author == "" || FoldAuthor(author) == q.author
}

func (q Query) collect(ctx context.Context, s *store.Store, tx *sql.Tx, r *Results) error {
	rows, err := tx.QueryContext(ctx, candidatesSQL, q.match, q.site, q.site, q.from, q.from, q.to, q.to)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	skip := (r.Page - 1) * r.Size
	files := 0
	for {
		var docs []store.SearchDocument
		var ids []source.ArticleID
		limit := min(64, skip+r.Size+1-len(r.Hits))
		for len(docs) < limit && rows.Next() {
			d, err := scanDocument(rows)
			if err != nil {
				return err
			}
			if !q.MatchesAuthor(d.Author) {
				continue
			}
			docs = append(docs, d)
			ids = append(ids, d.ID)
		}
		if err = rows.Err(); err != nil || len(docs) == 0 {
			return err
		}
		before, err := store.SearchRecords(ctx, s.DB, ids, q.subscription)
		if err != nil {
			return err
		}
		var verified []Hit
		for _, d := range docs {
			record := before[d.ID]
			if record.SearchDocument != d {
				r.Skipped = true
				continue
			}
			if !record.Subscribed {
				continue
			}
			if addr, err := source.Resolve(d.URL); err != nil || addr.ArticleID() != d.ID || addr.URL != d.URL || addr.Adapter != d.Site {
				r.Skipped = true
				continue
			}
			if files >= 4096 {
				r.Incomplete = true
				break
			}
			files++
			md, err := markdown(ctx, s, d)
			if err != nil {
				r.Skipped = true
				continue
			}
			blocks, err := extract(ctx, md)
			if err != nil {
				r.Skipped = true
				continue
			}
			h, ok := q.evidence(d, blocks)
			if ok {
				verified = append(verified, h)
			}
		}
		if len(verified) > 0 {
			after, err := store.SearchRecords(ctx, s.DB, ids, q.subscription)
			if err != nil {
				return err
			}
			for _, h := range verified {
				current := after[h.ID]
				if before[h.ID].SearchDocument != current.SearchDocument || !current.Subscribed {
					r.Skipped = true
					continue
				}
				if skip > 0 {
					skip--
					continue
				}
				if len(r.Hits) == r.Size {
					r.More = r.Page < 1000
					r.Incomplete = !r.More
					return nil
				}
				h.Origins = current.Origins
				r.Hits = append(r.Hits, h)
			}
		}
		if r.Incomplete || len(docs) < limit {
			return nil
		}
	}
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
