package web

import (
	"net/http"
	"slices"
	"strings"

	"github.com/jtprogru/afterlink/internal/article"
	"github.com/jtprogru/afterlink/internal/catalog"
	"github.com/jtprogru/afterlink/internal/store"
)

type uiCatalogSubscription struct{ ID, Name string }

type uiCatalogItem struct {
	ID, Seq, Title, Author, Site, Original      string
	Published                                   *string
	Topics, Types                               []string
	Complexity                                  string
	FromInbox, HasHistory, Readable, CanProcess bool
	MissingCopy, Attention                      bool
	Subscriptions                               []uiCatalogSubscription
	Badges                                      []catalogOption
}

func (s *Server) uiCatalogItem(a *catalog.Article) *uiCatalogItem {
	if a == nil {
		return nil
	}
	item := &uiCatalogItem{
		ID: string(a.ID), Seq: uiID(a.Seq), Title: a.Name(), Author: strings.TrimSpace(a.Author), Site: a.Adapter, Original: a.Original(),
		Topics: append([]string{}, a.Topics...), Types: append([]string{}, a.Types...), Complexity: article.ComplexityLabel(a.Complexity),
		FromInbox: a.Origin == "inbox", HasHistory: a.HTMLID != 0, Readable: a.Readable,
		MissingCopy: a.MissingCopy, Attention: a.Status == "check" || a.HasError,
		CanProcess:    s.processing != nil && a.Status == "waiting" && !a.Readable && !a.HasError && a.Active == "" && !a.MissingCopy,
		Subscriptions: make([]uiCatalogSubscription, len(a.Subscriptions)),
	}
	if a.Date != "" {
		item.Published = &a.Date
	}
	for i, sub := range a.Subscriptions {
		item.Subscriptions[i] = uiCatalogSubscription{uiID(sub.ID), sub.Name}
	}
	badge := func(state, label string) { item.Badges = append(item.Badges, catalogOption{state, label}) }
	if a.MissingCopy {
		badge("failed", "Недоступна без копии")
		return item
	}
	if a.Active != "" {
		badge(a.Active, catalogStates[a.Active])
	}
	if a.Active == "" || a.Status != "waiting" {
		badge(a.Status, catalogStates[a.Status])
	}
	if a.Manual {
		badge("manual", "Из браузера")
	}
	if a.Unavailable {
		badge("failed", "Оригинал недоступен")
	}
	if a.HasError && (!a.Unavailable || a.Manual) {
		if a.Active != "" {
			badge("failed", "Предыдущая ошибка")
		} else {
			badge("failed", "Ошибка")
		}
	}
	return item
}

func (s *Server) uiCatalogItems(articles []*catalog.Article) []*uiCatalogItem {
	items := make([]*uiCatalogItem, len(articles))
	for i, a := range articles {
		items[i] = s.uiCatalogItem(a)
	}
	return items
}

func (s *Server) uiCatalog(r *http.Request, name string, data any) (any, error) {
	// Отсутствие отдельного списка не означает, что в нём ноль статей.
	missing := func(n int) *int {
		if s.store != nil {
			return nil
		}
		return &n
	}
	switch name {
	case "dashboard":
		d := data.(dashboardData)
		canonical := "/"
		query := r.URL.Query()
		query.Del("another")
		query.Del("suggestion")
		if d.Suggestion != nil {
			query.Set("suggestion", string(d.Suggestion.ID))
		}
		if len(query) > 0 {
			canonical += "?" + query.Encode()
		}
		return map[string]any{
			"Canonical": canonical, "Counts": d.Counts, "Percent": d.Percent, "Missing": missing(d.Missing), "Unavailable": d.Unavailable,
			"Groups": d.Groups, "Peak": d.Peak, "Recent": s.uiCatalogItems(d.Recent), "Older": s.uiCatalogItems(d.Older), "NextOld": string(d.NextOld),
			"Suggestion": s.uiCatalogItem(d.Suggestion), "CanChange": d.CanChange, "Heartbeat": d.Heartbeat, "Online": d.Online,
		}, nil
	case "collection":
		p := data.(catalogPage)
		return map[string]any{"Canonical": r.URL.RequestURI(), "Items": s.uiCatalogItems(p.Items), "ExcludeUnavailable": s.store == nil}, nil
	case "catalog":
		p := data.(*catalogPage)
		values := make(map[string]string, len(p.Values))
		for key := range p.Values {
			values[key] = p.Values.Get(key)
		}
		for i, field := range p.Fields {
			if field.Options == nil {
				p.Fields[i].Options = []catalogOption{}
			}
		}
		flags := p.Flags
		if s.store == nil {
			flags = slices.Concat(flags, []string{"missing"})
		}
		return map[string]any{
			"Canonical": r.URL.RequestURI(), "Items": s.uiCatalogItems(p.Items), "RequiresSeq": p.RequiresSeq,
			"Paging":       uiPage{Page: p.Page, Size: p.Size, HasNext: p.Next != 0, Total: &p.Total},
			"CatalogTotal": p.CatalogTotal, "Missing": missing(p.Missing), "Counts": p.Counts,
			"Start": p.Start, "End": p.End, "Status": p.Status, "Sort": p.Sort, "Current": p.Current, "Included": p.Included,
			"Fields": p.Fields, "Values": values, "Applied": append([]catalogOption{}, p.Applied...), "Labels": p.Labels,
			"Sizes": p.Sizes, "Statuses": p.Statuses, "Flags": flags, "Heartbeat": p.Heartbeat, "Online": p.Online,
		}, nil
	}
	return nil, store.ErrInvalid
}
