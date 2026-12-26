package web

import (
	"net/http"
	"strings"

	"github.com/jtprogru/afterlink/internal/search"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

type uiSearchSegment struct {
	Text string
	Mark bool
}

type uiSearchHit struct {
	ID, SnapshotID, Title, Author, Site, Original string
	Published                                     *string
	Origins, Section                              string
	Subscriptions                                 []uiCatalogSubscription
	BlockNo                                       *int
	Excerpt                                       []uiSearchSegment
}

func uiSearchSubscriptions(subs []store.LibrarySubscription) []uiCatalogSubscription {
	out := make([]uiCatalogSubscription, len(subs))
	for i, sub := range subs {
		out[i] = uiCatalogSubscription{ID: uiID(sub.ID), Name: sub.Name}
	}
	return out
}

func uiSearchResult(h search.Hit) uiSearchHit {
	hit := uiSearchHit{
		ID: string(h.ID), SnapshotID: uiID(h.SnapshotID), Title: strings.TrimSpace(h.Title),
		Author: strings.TrimSpace(h.Author), Site: h.Site, Section: h.Section,
		Subscriptions: uiSearchSubscriptions(h.Subscriptions), Excerpt: make([]uiSearchSegment, len(h.Excerpt)),
	}
	if hit.Title == "" {
		hit.Title = "Статья №" + uiID(h.Seq)
	}
	if addr, err := source.Resolve(h.URL); err == nil && addr.ArticleID() == h.ID && addr.URL == h.URL {
		hit.Original = addr.URL
	}
	if day, _, _ := strings.Cut(h.PublishedAt, "T"); day != "" {
		hit.Published = &day
	}
	if len(h.Subscriptions) == 0 {
		hit.Origins = h.Origins
	}
	if h.BlockNo > 0 {
		hit.BlockNo = &h.BlockNo
	}
	for i, segment := range h.Excerpt {
		hit.Excerpt[i] = uiSearchSegment{Text: segment.Text, Mark: segment.Mark}
	}
	return hit
}

func (s *Server) uiSearch(_ *http.Request, name string, data any) (any, error) {
	switch name {
	case "fragment":
		e := data.(search.Evidence)
		return map[string]any{
			"ID": string(e.ID), "SnapshotID": uiID(e.SnapshotID), "Title": e.Title, "Section": e.Section,
			"Before": e.Before, "Text": e.Text, "After": e.After,
		}, nil
	case "search":
		p := data.(searchPage)
		q := p.Query
		hits := make([]uiSearchHit, len(p.Hits))
		for i, h := range p.Hits {
			hits[i] = uiSearchResult(h)
		}
		return map[string]any{
			"Query": map[string]string{
				"Q": q.Get("q"), "Site": q.Get("site"), "Author": q.Get("author"), "SubscriptionID": q.Get("subscription_id"),
				"PublishedFrom": q.Get("published_from"), "PublishedTo": q.Get("published_to"),
			},
			"Sites": append([]string{}, p.Sites...), "Subscriptions": uiSearchSubscriptions(p.Subscriptions),
			"Paging":     uiPage{Page: p.Page, Size: p.Size, HasNext: p.More},
			"Generation": p.Generation, "Version": p.Version, "Hits": hits,
			"Documents": p.Documents, "Completed": uiTime(p.Completed), "Verified": p.Verified, "CheckedTotal": p.Total,
			"Invalid": p.Invalid, "Missing": p.Missing, "Empty": p.Empty,
			"Changed": p.Changed, "Partial": p.Partial, "Incomplete": p.Incomplete,
		}, nil
	}
	return nil, store.ErrInvalid
}
