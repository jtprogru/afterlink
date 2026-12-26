package migrate

import (
	"maps"
	"testing"

	"github.com/jtprogru/afterlink/internal/search"
	"github.com/jtprogru/afterlink/internal/store"
)

func TestCompareSearchHits(t *testing.T) {
	body := search.Hit{ID: "a", SnapshotID: 1, BlockNo: 2, Section: "Раздел", Origins: "Источник",
		Excerpt: []search.Segment{{Text: "слово", Mark: true, Start: 5, End: 10}}}
	title := search.Hit{ID: "b", SnapshotID: 3, Title: "слово"}
	converted := body
	converted.Origins = ""
	converted.Subscriptions = []store.LibrarySubscription{{ID: 7}}
	left, right := searchHits{}, searchHits{}
	if !left.add([]search.Hit{body, title}) || !right.add([]search.Hit{title}) || !right.add([]search.Hit{converted}) {
		t.Fatal("отклонены разные статьи")
	}
	if !maps.EqualFunc(left, right, sameSearchHit) {
		t.Fatal("порядок и преобразование подписок не должны влиять на сверку")
	}
	if right.add([]search.Hit{converted}) {
		t.Fatal("принят повтор статьи на следующей странице")
	}
	for _, change := range []func(*search.Hit){
		func(h *search.Hit) { h.SnapshotID++ },
		func(h *search.Hit) { h.BlockNo++ },
		func(h *search.Hit) { h.Section = "Другой" },
		func(h *search.Hit) { h.Excerpt = []search.Segment{{Text: "слово", Mark: true, Start: 6, End: 11}} },
	} {
		other := converted
		change(&other)
		if sameSearchHit(body, other) {
			t.Fatalf("не замечено отличие: %+v", other)
		}
	}
}

func TestCompareSearchCompletePage(t *testing.T) {
	page := search.Results{Coverage: search.Coverage{Generation: "первая"}, Size: 50}
	if !completeSearchPage(page) {
		t.Fatal("по непустому запросу допустимо ноль совпадений")
	}
	for _, change := range []func(*search.Results){
		func(r *search.Results) { r.Generation = "" },
		func(r *search.Results) { r.Changed = true },
		func(r *search.Results) { r.Incomplete = true },
		func(r *search.Results) { r.Skipped = true },
		func(r *search.Results) { r.More = true },
	} {
		incomplete := page
		change(&incomplete)
		if completeSearchPage(incomplete) {
			t.Fatalf("принята неполная выдача: %#v", incomplete)
		}
	}
}

func TestCompareSearchInvalidQuery(t *testing.T) {
	for _, raw := range []string{" \t", `"без пары`, "слово\nдругое"} {
		if n, err := compareSearch(t.Context(), nil, nil, raw); n != (matches{}) || err != store.ErrConflict {
			t.Fatalf("неверный запрос: %v, %v", n, err)
		}
	}
}
