package web

import (
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"

	"golang.org/x/text/cases"

	"github.com/jtprogru/afterlink/internal/catalog"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

var catalogLabels = map[string]string{
	"q": "Поиск", "topic": "Тематика", "year": "Год", "author": "Автор", "label": "Тип публикации", "complexity": "Сложность", "site": "Сайт", "subscription_id": "Подписка", "status": "Статус",
	"readable": "Можно читать локально", "manual_html": "Сохранены из браузера", "attention": "Нужны действия", "unavailable": "Недоступен оригинал", "known": "Указана сложность", "missing": "Недоступны без копии",
	"total": "Все статусы", "saved": "Сохранены", "waiting": "Ожидают", "html": "Только HTML", "check": "Проверить", "errors": "Ошибки",
}

var catalogStates = map[string]string{"saved": "Сохранена", "waiting": "Ожидает", "html": "Только HTML", "check": "Требует проверки", "queued": "В очереди", "running": "В работе", "retry_wait": "Ожидает повтора", "paused": "На паузе"}

type catalogOption struct{ Value, Label string }
type catalogField struct {
	Key, Label, Current string
	Options             []catalogOption
}

type catalogPage struct {
	catalog.Result
	libraryHeader
	CatalogTotal    int
	Missing         int
	Labels, States  map[string]string
	Statuses, Flags []string
	Sizes           []int
	Fields          []catalogField
	Applied         []catalogOption
	Current         string
	Included        bool
	RequiresSeq     bool
	Numbers         []int
	Prev, Next      int
}

func (s *Server) catalog(w http.ResponseWriter, r *http.Request) {
	q, err := catalog.Parse(r.URL.Query())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	postgres := s.store == nil
	if !postgres && q.Values.Has("missing") {
		s.fail(w, r, store.ErrInvalid)
		return
	}
	snapshot, err := s.reader.Library(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	l := catalog.New(snapshot.Articles, q, postgres)
	requested := q.Page
	// После удаления последней строки SPA возвращается на ближайшую страницу.
	// Для старой ссылки без фильтров автономный интерфейс сохраняет 404.
	if isUI(r) && !q.Filtered {
		q.Page = min(q.Page, max(1, (len(l.Articles)+q.Size-1)/q.Size))
	}
	result, err := l.Select(q)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if result.Page != requested {
		q.Values.Set("page", strconv.Itoa(result.Page))
	}
	r.URL.RawQuery = q.Values.Encode()
	q.Values.Del("page")
	p := catalogPage{Result: result, RequiresSeq: s.requiresArticleSeq(), libraryHeader: newLibraryHeader(snapshot, s.now()), CatalogTotal: len(l.Articles), Missing: l.Missing,
		Labels: catalogLabels, States: catalogStates, Statuses: catalog.Statuses, Flags: catalog.Flags, Sizes: catalog.Sizes}
	p.filters(l, snapshot.Subscriptions, !s.readOnly() || len(snapshot.Subscriptions) > 0)
	p.navigation()
	title := "Каталог"
	if q.Values.Has("missing") {
		title = catalogLabels["missing"]
	} else if postgres && q.Values.Has("unavailable") {
		title = "Все недоступные оригиналы"
	}
	s.render(w, r, 200, "catalog", title, &p)
}

func (p *catalogPage) filters(l catalog.Library, subs []store.LibrarySubscription, withSubscriptions bool) {
	fold := cases.Fold()
	keys := append(slices.Clone(catalog.Facets), "site")
	if withSubscriptions {
		keys = append(keys, "subscription_id")
	}
	for _, key := range keys {
		f := catalogField{Key: key, Label: catalogLabels[key]}
		current := p.Values.Get(key)
		switch key {
		case "site":
			for _, site := range source.Domains() {
				f.Options = append(f.Options, catalogOption{site, site})
			}
		case "subscription_id":
			for _, sub := range subs {
				f.Options = append(f.Options, catalogOption{strconv.FormatInt(sub.ID, 10), fmt.Sprintf("%s · №%d", sub.Name, sub.ID)})
			}
		default:
			for _, group := range l.GroupBy(key) {
				f.Options = append(f.Options, catalogOption{group.Name, group.Name})
			}
		}
		if current != "" {
			target := fold.String(current)
			for _, opt := range f.Options {
				if fold.String(opt.Value) == target {
					f.Current = opt.Value
					break
				}
			}
			if f.Current == "" {
				f.Current = current
				f.Options = append(f.Options, catalogOption{current, current})
			}
		}
		p.Fields = append(p.Fields, f)
	}
	for _, key := range slices.Sorted(maps.Keys(p.Values)) {
		value := p.Values.Get(key)
		if key == "size" || key == "sort" || key == "status" && value == "total" {
			continue
		}
		if key == "status" {
			value = catalogLabels[value]
		}
		label := catalogLabels[key]
		if key != "missing" && !slices.Contains(catalog.Flags, key) {
			label += ": " + value
		}
		p.Applied = append(p.Applied, catalogOption{p.Link(key, ""), label})
	}
	if p.Status != "total" || !p.Filtered {
		p.Current = p.Status
	} else if p.Values.Has("attention") && p.Total > 0 {
		switch p.Counts["errors"] {
		case p.Total:
			p.Current = "errors"
		case 0:
			p.Current = "check"
		default:
			p.Included = true
		}
	}
}

func (p *catalogPage) Link(key, value string) string {
	v := maps.Clone(p.Values)
	if value == "" {
		v.Del(key)
	} else {
		v.Set(key, value)
	}
	u := url.URL{Path: "/catalog", RawQuery: v.Encode()}
	if key != "status" || value == "" {
		u.Fragment = "articles"
	}
	return u.String()
}

func (p *catalogPage) navigation() {
	current := p.Page
	if current > 1 {
		p.Prev = current - 1
	}
	if current < p.Pages {
		p.Next = current + 1
	}
	first, last := max(1, current-2), min(p.Pages, current+2)
	if first <= 3 {
		first = 1
	}
	if last >= p.Pages-2 {
		last = p.Pages
	}
	if first > 1 {
		p.Numbers = append(p.Numbers, 1, 0)
	}
	for i := first; i <= last; i++ {
		p.Numbers = append(p.Numbers, i)
	}
	if last < p.Pages {
		p.Numbers = append(p.Numbers, 0, p.Pages)
	}
}

type catalogPager struct {
	*catalogPage
	Position string
}

func (p *catalogPage) Pager(position string) catalogPager { return catalogPager{p, position} }
