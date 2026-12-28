//go:build e2e

package e2e

import (
	"context"
	"maps"
	"net/url"
	"slices"
	"strconv"

	"github.com/jtprogru/afterlink/internal/search"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

func (m *browserLibrary) Find(_ context.Context, v url.Values) (search.Results, error) {
	var r search.Results
	q, err := search.ParseQuery(v, &r)
	if err != nil {
		return r, err
	}
	sites := make(map[string]bool)
	for _, card := range m.cards {
		sites[card.Address.Adapter] = true
	}
	r.Sites = slices.Sorted(maps.Keys(sites))
	r.Sites = r.Sites[:min(100, len(r.Sites))]
	if err := q.IncludeSite(&r, func(site string) (bool, error) { return sites[site], nil }); err != nil {
		return r, err
	}

	// Выдача задана номерами статей из сценариев, без поиска по их содержимому.
	var cards []*store.ArticleCard
	first, last := 1, 11
	switch m.kind {
	case "empty":
		first, last = 42, 42
	case "large":
		return r, nil
	}
	for n := first; n <= last; n++ {
		addr, err := source.Resolve(articleURL(n))
		if err != nil {
			return r, err
		}
		if card := m.cards[addr.ArticleID()]; card != nil && card.Current.ID != 0 {
			cards = append(cards, card)
		}
	}
	if len(cards) == 0 {
		return r, nil
	}
	r.Subscriptions = cards[0].Subscriptions
	r.Documents, r.Verified, r.Total = len(cards), len(cards), len(m.cards)
	r.Completed = m.now.UnixMilli()
	r.Generation = strconv.FormatInt(cards[0].Current.ID, 10)
	r.BindGeneration(v)
	if r.Empty || r.Changed || v.Get("site") != "" && v.Get("site") != "habr.com" {
		return r, nil
	}

	var excerpt []search.Segment
	var block int
	var section string
	term := v.Get("q")
	switch {
	case term == `"свежесть данных"`:
		prefix := "Синтетическая публикация: "
		block, section = 2, "Проверка результата"
		if m.kind == "empty" {
			if cards[0].Current.ID == 3 {
				return r, nil
			}
			section, prefix = "Проверка", "Перед публикацией проверим "
		}
		excerpt = []search.Segment{{Text: prefix}, {Text: "свежесть данных", Mark: true}, {Text: "."}}
	case m.kind == "corpus" && (term == "CI/CD" || term == "error_budget"):
		cards = cards[:1]
		block, section = 3, "Проверка результата"
		excerpt = []search.Segment{{Text: "CI/CD", Mark: term == "CI/CD"}, {Text: " "}, {Text: "error_budget", Mark: term == "error_budget"}}
	case m.kind == "corpus" && term == "API": // Только в названии.
	default:
		return r, nil
	}
	if sub := v.Get("subscription_id"); sub != "" {
		if m.kind != "corpus" || sub != "1" {
			return r, nil
		}
		cards = cards[:1]
	}
	start := min((r.Page-1)*r.Size, len(cards))
	end := min(start+r.Size, len(cards))
	r.More = end < len(cards)
	for _, card := range cards[start:end] {
		r.Hits = append(r.Hits, search.Hit{
			ID: card.ID, Seq: card.Seq, SnapshotID: card.Current.ID, URL: card.Address.URL, Site: card.Address.Adapter,
			Title: card.Meta.Title, Author: card.Meta.Author, PublishedAt: card.Meta.PublishedAt, Subscriptions: card.Subscriptions,
			BlockNo: block, Section: section, Excerpt: excerpt,
		})
	}
	return r, nil
}

func (m *browserLibrary) Fragment(ctx context.Context, id source.ArticleID, snapshot int64, number int, version string) (search.Evidence, error) {
	var e search.Evidence
	if snapshot < 1 || number < 1 {
		return e, store.ErrNotFound
	}
	v, err := m.Snapshot(ctx, id, snapshot)
	if err != nil {
		return e, err
	}
	if v.MD.ID == 0 {
		return e, store.ErrNotFound
	}
	card := m.cards[id]
	if snapshot != card.Current.ID || version != search.MapVersion {
		return e, search.ErrChanged
	}
	e = search.Evidence{ID: id, SnapshotID: snapshot, Title: card.Meta.Title, Section: "Проверка результата",
		Text: "Синтетическая публикация: свежесть данных.", After: "CI CD error budget"}
	if m.kind == "empty" {
		e.Section, e.Text, e.After = "Проверка", "Перед публикацией проверим свежесть данных.", "const limit = 42"
		if snapshot == 3 {
			e.Text = "Перед публикацией проверим новую версию."
		}
	} else if card.Address.ExternalKey == "1" {
		e.After = `CI/CD error\_budget`
		if number == 3 {
			e.Before, e.Text, e.After = e.Text, e.After, "print(42)"
			return e, nil
		}
	}
	if number != 2 {
		return search.Evidence{}, store.ErrNotFound
	}
	e.Before = "## " + e.Section
	return e, nil
}
