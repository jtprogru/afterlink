package migrate

import (
	"context"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/jtprogru/afterlink/internal/postgres"
	"github.com/jtprogru/afterlink/internal/search"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

type searchHits map[source.ArticleID]search.Hit

func (hits searchHits) add(page []search.Hit) bool {
	for _, h := range page {
		if _, exists := hits[h.ID]; exists || h.ID == "" || h.SnapshotID < 1 {
			return false
		}
		hits[h.ID] = h
	}
	return true
}

// ID — ключ карты, а Origins и Subscriptions меняются при переносе подписок.
func sameSearchHit(a, b search.Hit) bool {
	return a.Seq == b.Seq && a.SnapshotID == b.SnapshotID && a.Title == b.Title && a.Site == b.Site &&
		a.Author == b.Author && a.PublishedAt == b.PublishedAt && a.URL == b.URL &&
		a.Section == b.Section && a.BlockNo == b.BlockNo && slices.Equal(a.Excerpt, b.Excerpt)
}

func completeSearchPage(r search.Results) bool {
	return !r.Empty && !r.Changed && !r.Skipped && !r.Incomplete && r.Generation != "" &&
		(!r.More || len(r.Hits) == r.Size)
}

type matches struct{ hits, fragments int }

func compareSearch(ctx context.Context, s *store.Store, l *postgres.Library, raw string) (matches, error) {
	if strings.TrimSpace(raw) == "" {
		return matches{}, store.ErrConflict
	}
	sqlite := url.Values{"q": {raw}, "size": {"50"}}
	pg := url.Values{"q": {raw}, "size": {"50"}}
	left, right := searchHits{}, searchHits{}
	for page := 1; ; page++ {
		sqlite.Set("page", strconv.Itoa(page))
		pg.Set("page", strconv.Itoa(page))
		a, err := search.Find(ctx, s, sqlite)
		if err != nil || !completeSearchPage(a) || !left.add(a.Hits) {
			return matches{}, store.ErrConflict
		}
		b, err := l.Find(ctx, pg)
		if err != nil || !completeSearchPage(b) || b.Report.Changed != 0 || !right.add(b.Hits) {
			return matches{}, store.ErrConflict
		}
		if a.Documents != b.Documents || a.More != b.More || len(a.Hits) != len(b.Hits) {
			return matches{}, store.ErrConflict
		}
		sqlite.Set("generation", a.Generation)
		pg.Set("generation", b.Generation)
		if !a.More {
			break
		}
	}
	if !maps.EqualFunc(left, right, sameSearchHit) {
		return matches{}, store.ErrConflict
	}
	result := matches{hits: len(left)}
	for _, h := range left {
		if h.BlockNo == 0 { // Совпало только название.
			continue
		}
		result.fragments++
		a, err := search.Fragment(ctx, s, h.ID, h.SnapshotID, h.BlockNo, search.MapVersion)
		if err != nil {
			return matches{}, store.ErrConflict
		}
		b, err := l.Fragment(ctx, h.ID, h.SnapshotID, h.BlockNo, search.MapVersion)
		if err != nil || a != b {
			return matches{}, store.ErrConflict
		}
	}
	// Фрагменты читаются отдельно от выдачи. Проверяем оба поколения и для одной страницы.
	sqlite.Del("page")
	pg.Del("page")
	if r, err := search.Find(ctx, s, sqlite); err != nil || !completeSearchPage(r) {
		return matches{}, store.ErrConflict
	}
	if r, err := l.Find(ctx, pg); err != nil || !completeSearchPage(r) || r.Report.Changed != 0 {
		return matches{}, store.ErrConflict
	}
	return result, nil
}
