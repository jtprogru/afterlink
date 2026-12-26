//go:build slice

package postgres

import (
	"context"
	"fmt"
	"io/fs"
	"net/url"
	"strconv"
	"testing"
	"time"

	"github.com/jtprogru/afterlink/internal/search"
)

// Запускать отдельно после TestSlice на его одноразовой установке.
func TestRanking(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	l, err := Open(ctx, connectSlice(t, ctx), sliceBucket(t, "afterlink-slice"))
	if err != nil {
		t.Fatal(err)
	}

	const term = "Рангопроба"
	var want []search.Hit
	// Сильнейшие совпадения добавляем после первой порции из 64 статей.
	// Внутри группы порядок добавления (seq) обратен номеру статьи на сайте.
	for _, group := range []struct {
		count, block         int
		title, body, heading string
	}{
		{68, 1, "Статья", term, "Раздел"},
		{2, 2, "Статья", "Текст", term},
		{2, 0, term, "Текст", "Раздел"},
	} {
		hits := make([]search.Hit, group.count)
		for i := range hits {
			key := strconv.Itoa(970072 - len(want) - i)
			id := queueArticle(t, ctx, l, key).ArticleID()
			raw := fmt.Sprintf(`<article data-article-id="%s"><h1>%s</h1><div id="post-content-body"><p>%s</p><h2>%s</h2><p>Контекст</p></div></article>`, key, group.title, group.body, group.heading)
			job, err := l.PrepareManual(ctx, id, 0, []byte(raw))
			if err != nil {
				t.Fatal(id, err)
			}
			if _, err := l.Publish(ctx, job); err != nil {
				t.Fatal(id, err)
			}
			hits[i] = search.Hit{ID: id, BlockNo: group.block}
		}
		want = append(hits, want...)
	}
	if _, err := l.UpdateIndex(ctx); err != nil {
		t.Fatal(err)
	}

	check := func(t *testing.T, got []search.Hit, start, end int) {
		t.Helper()
		if len(got) != end-start {
			t.Fatalf("позиции %d–%d: получено %d", start+1, end, len(got))
		}
		for i, hit := range got {
			w := want[start+i]
			if hit.ID != w.ID || hit.BlockNo != w.BlockNo {
				t.Fatalf("позиция %d: %s блок %d, нужен %s блок %d", start+i+1, hit.ID, hit.BlockNo, w.ID, w.BlockNo)
			}
		}
	}
	v := url.Values{"q": {term}, "size": {"10"}}
	t.Run("budget", func(t *testing.T) {
		r, err := l.find(ctx, v, 5)
		if err != nil || !r.Incomplete || r.Skipped || r.Changed || r.More {
			t.Fatal("бюджет на пять совпадений", r, err)
		}
		check(t, r.Hits, 0, 5)
	})
	t.Run("missing object does not shift pages", func(t *testing.T) {
		card, err := l.Card(ctx, want[0].ID)
		if err != nil {
			t.Fatal(err)
		}
		broken := *l
		broken.objects = damagedReader{l.objects, card.Current.MD.Key, fs.ErrNotExist}
		first, err := broken.Find(ctx, v)
		if err != nil || !first.Skipped || !first.More {
			t.Fatal("не показан пропуск", err)
		}
		check(t, first.Hits, 1, 10)
		next, err := l.Find(ctx, url.Values{"q": {term}, "size": {"10"}, "page": {"2"}, "generation": {first.Generation}})
		if err != nil || next.Changed {
			t.Fatal("переход после восстановления", err)
		}
		check(t, next.Hits, 10, 20)
	})
	for start := 0; start < len(want); start += 10 {
		end := min(start+10, len(want))
		v.Set("page", strconv.Itoa(start/10+1))
		r, err := l.Find(ctx, v)
		if err != nil || r.Incomplete || r.Skipped || r.Changed || r.More != (end < len(want)) {
			t.Fatal("страница", v.Get("page"), r, err)
		}
		check(t, r.Hits, start, end)
		v.Set("generation", r.Generation)
	}
	last := want[len(want)-1]
	if err := l.UpdateMetadata(ctx, last.ID, 1, "Статья", "Straße"); err != nil {
		t.Fatal(err)
	}
	if n, err := l.UpdateIndex(ctx); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	filtered, err := l.find(ctx, url.Values{"q": {term}, "author": {"  STRASSE  "}}, 1)
	if err != nil || filtered.Incomplete || len(filtered.Hits) != 1 || filtered.Hits[0].ID != last.ID {
		t.Fatal("автор за границей бюджета", len(filtered.Hits), filtered.Incomplete, err)
	}
}
