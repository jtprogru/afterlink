package catalog

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"golang.org/x/text/cases"

	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

var fold = cases.Fold()

type Article struct {
	*store.LibraryRow
	Date          string
	published     time.Time
	titleKey      string
	Topics, Types []string
	Readable      bool
}

func (a *Article) Original() string {
	addr, err := source.Resolve(a.URL)
	if err != nil || addr.ArticleID() != a.ID || addr.URL != a.URL {
		return ""
	}
	return addr.URL
}

func (a *Article) Name() string {
	if strings.TrimSpace(a.Title) == "" {
		return fmt.Sprintf("Статья №%d", a.Seq)
	}
	return a.Title
}

func uniqueNames(names []string) []string {
	seen := make(map[string]bool)
	var result []string
	for _, name := range names {
		name = strings.TrimSpace(name)
		key := fold.String(name)
		if key != "" && !seen[key] {
			seen[key] = true
			result = append(result, name)
		}
	}
	return result
}

func (a *Article) names(key string) []string {
	switch key {
	case "topic":
		return a.Topics
	case "label":
		return a.Types
	case "year":
		if a.Date != "" {
			return []string{a.Date[:4]}
		}
	case "author":
		return []string{a.Author}
	case "complexity":
		return []string{a.Complexity}
	}
	return nil
}

func (a *Article) flag(name string) bool {
	switch name {
	case "readable":
		return a.Readable
	case "manual_html":
		return a.Manual
	case "unavailable":
		return a.Unavailable
	case "attention":
		return a.Status == "check" || a.HasError
	case "known":
		return strings.TrimSpace(a.Complexity) != ""
	}
	return false
}

type Group struct {
	Name            string
	Total, Readable int
	key             string
}

type Library struct {
	Missing, Unavailable int
	Articles, Candidates []*Article
	Counts               map[string]int
	sites                map[string]bool
}

func count(counts map[string]int, a *Article) {
	counts["total"]++
	counts[a.Status]++
	if a.HasError {
		counts["errors"]++
	}
}

// New отделяет недоступные оригиналы до подсчёта групп и выбора рекомендаций.
func New(rows []store.LibraryRow, q Query, separateUnavailable bool) Library {
	missing := q.Values.Has("missing")
	unavailable := separateUnavailable && q.Values.Has("unavailable")
	l := Library{Articles: make([]*Article, 0, len(rows)), Counts: make(map[string]int), sites: make(map[string]bool)}
	for i := range rows {
		r := &rows[i]
		l.sites[r.Adapter] = true
		if r.MissingCopy {
			l.Missing++
		}
		if r.Unavailable {
			l.Unavailable++
		}
		if missing && !r.MissingCopy || unavailable && !r.Unavailable {
			continue
		}
		if !missing && !unavailable && r.MissingCopy {
			continue
		}
		a := &Article{LibraryRow: r, Readable: r.HTMLID != 0 && r.Status != "check"}
		a.titleKey = fold.String(strings.TrimSpace(r.Title))
		a.Topics = uniqueNames(source.Topics(r.Adapter, r.Metadata))
		a.Types = uniqueNames(source.PublicationTypes(r.Adapter, r.Metadata))
		if stamp, err := time.Parse(time.RFC3339, r.PublishedAt); err == nil && stamp.Year() > 0 {
			a.published = stamp
			a.Date = stamp.Format(time.DateOnly)
		}
		l.Articles = append(l.Articles, a)
		if a.Readable && a.MDID != 0 && a.Status == "saved" && (!separateUnavailable || !a.Unavailable) {
			l.Candidates = append(l.Candidates, a)
		}
		count(l.Counts, a)
		for _, key := range Flags {
			if a.flag(key) {
				l.Counts[key]++
			}
		}
	}
	return l
}

func (l Library) GroupBy(key string) []Group {
	groups := []Group{}
	indices := make(map[string]int)
	for _, a := range l.Articles {
		for _, name := range a.names(key) {
			name = strings.TrimSpace(name)
			if name == "" {
				continue
			}
			k := fold.String(name)
			i, found := indices[k]
			if !found {
				i = len(groups)
				indices[k] = i
				groups = append(groups, Group{Name: name, key: k})
			}
			groups[i].Total++
			if a.Readable {
				groups[i].Readable++
			}
		}
	}
	slices.SortFunc(groups, func(a, b Group) int {
		if key != "year" && a.Total != b.Total {
			return cmp.Compare(b.Total, a.Total)
		}
		return cmp.Compare(a.key, b.key)
	})
	return groups
}

func (l Library) Older(now time.Time, start source.ArticleID) []*Article {
	y, m, d := now.UTC().Date()
	// Do not normalize 29 February into March in a non-leap cutoff year.
	cutoff := fmt.Sprintf("%04d-%02d-%02d", y-5, m, d)
	var old []*Article
	pos := 0
	for _, a := range l.Articles {
		if a.Date != "" && a.Date < cutoff {
			if a.ID == start && start != "" {
				pos = len(old)
			}
			old = append(old, a)
		}
	}
	return append(old[pos:], old[:pos]...)
}

type Result struct {
	Query
	Items                    []*Article
	Sites                    []string
	Counts                   map[string]int
	Total, Pages, Start, End int
}

func (l Library) Select(q Query) (Result, error) {
	site := q.Values.Get("site")
	if site != "" && !l.sites[site] && !slices.Contains(source.Domains(), site) {
		return Result{}, store.ErrInvalid
	}
	sites := slices.Sorted(maps.Keys(l.sites))
	p := Result{Query: q, Counts: make(map[string]int), Sites: sites[:min(100, len(sites))]}
	term := fold.String(q.Values.Get("q"))
	facets := make(map[string]string)
	for _, key := range Facets {
		if val := q.Values.Get(key); val != "" {
			facets[key] = fold.String(val)
		}
	}
articles:
	for _, a := range l.Articles {
		if site != "" && a.Adapter != site {
			continue
		}
		if q.SubscriptionID != 0 && !slices.ContainsFunc(a.Subscriptions, func(s store.LibrarySubscription) bool { return s.ID == q.SubscriptionID }) {
			continue
		}
		for _, flag := range Flags {
			if q.Values.Has(flag) && !a.flag(flag) {
				continue articles
			}
		}
		for key, value := range facets {
			if !slices.ContainsFunc(a.names(key), func(name string) bool { return fold.String(strings.TrimSpace(name)) == value }) {
				continue articles
			}
		}
		if term != "" && !strings.Contains(a.titleKey, term) && !strings.Contains(fold.String(a.Author), term) {
			continue
		}
		count(p.Counts, a)
		if q.Status == "total" || q.Status == a.Status || q.Status == "errors" && a.HasError {
			p.Items = append(p.Items, a)
		}
	}
	switch q.Sort {
	case "title":
		slices.SortStableFunc(p.Items, func(a, b *Article) int {
			if a.titleKey == "" || b.titleKey == "" {
				return cmp.Compare(len(b.titleKey), len(a.titleKey))
			}
			return cmp.Compare(a.titleKey, b.titleKey)
		})
	case "published":
		slices.SortStableFunc(p.Items, func(a, b *Article) int {
			if a.Date == "" || b.Date == "" {
				return cmp.Compare(len(b.Date), len(a.Date))
			}
			return b.published.Compare(a.published)
		})
	}
	p.Total = len(p.Items)
	p.Pages = max(1, (p.Total+q.Size-1)/q.Size)
	if p.Page > p.Pages {
		if !q.Filtered {
			return Result{}, store.ErrNotFound
		}
		p.Page = p.Pages
	}
	offset := (p.Page - 1) * p.Size
	p.Start = offset + 1
	p.End = min(offset+p.Size, p.Total)
	p.Items = p.Items[offset:p.End]
	return p, nil
}
