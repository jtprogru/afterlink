//go:build slice

package postgres

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jtprogru/afterlink/internal/catalog"
	"github.com/jtprogru/afterlink/internal/search"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

func testWebSearch(t *testing.T, ctx context.Context, l, second *Library) {
	t.Helper()
	index := func(id source.ArticleID) {
		t.Helper()
		// Не забираем оставленные для холодной копии события других статей.
		tag, err := l.conn.Exec(ctx, `UPDATE public.outbox SET next_at='-infinity' WHERE article_id=$1 AND delivered_at IS NULL`, id)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatal("событие поиска", err)
		}
		if ok, err := l.IndexNext(ctx); err != nil || !ok {
			t.Fatal("индексация", err)
		}
	}
	addr, err := source.Resolve("https://habr.com/ru/articles/98000/")
	if err != nil {
		t.Fatal(err)
	}
	id := addr.ArticleID()
	if _, err := l.AddArticles(ctx, []source.Address{addr}, fixtureTime); err != nil {
		t.Fatal(err)
	}
	raw := `<article data-article-id="98000"><h1>Вебпоиск</h1><a class="tm-user-info__username">Ёж</a><time datetime="2024-12-31T23:59:59-05:00"></time><div id="post-content-body"><h2>Раздел</h2><p>Дисковая квота CI CD</p><p>Контекст</p></div></article>`
	job, err := l.PrepareManual(ctx, id, 0, []byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := l.Publish(ctx, job)
	if err != nil {
		t.Fatal(err)
	}
	const text = `Вебпоиск "дисковая квота"`
	v := url.Values{"q": {text}, "site": {"habr.com"}, "author": {" ёЖ "}, "published_from": {"2024-12-31"}, "published_to": {"2024-12-31"}}
	pending, err := l.Find(ctx, v)
	if err != nil || len(pending.Hits) != 0 || pending.Report.Changed < 1 || pending.Documents+pending.Report.Changed+pending.WithoutMD != pending.Total {
		t.Fatal("не показано отставание", pending, err)
	}
	index(id)
	reads := 0
	reader := *l
	reader.objects = duringRead{l.objects, func() {
		if l.sliceConn().PgConn().TxStatus() != 'I' || l.sliceConn().PgConn().IsBusy() {
			t.Fatal("чтение объекта с открытым запросом или транзакцией")
		}
		reads++
	}}
	for _, filters := range []url.Values{
		{"q": {"Вебпоиск CI/CD"}}, {"q": {text}, "site": {"xakep.ru"}}, {"q": {text}, "author": {"ё"}},
		{"q": {text}, "published_from": {"2025-01-01"}}, {"q": {text}, "published_to": {"2024-12-30"}}, {"q": {text}, "subscription_id": {"1"}},
	} {
		if r, err := reader.Find(ctx, filters); err != nil || len(r.Hits) != 0 || reads != 0 {
			t.Fatal("ложный кандидат", filters, r, reads, err)
		}
	}
	if r, err := reader.Find(ctx, nil); err != nil || !r.Empty || r.Size != 25 || r.Page != 1 || reads != 0 {
		t.Fatal("пустой запрос", r, err)
	}
	if _, err := reader.Find(ctx, url.Values{"size": {"30"}}); !errors.Is(err, store.ErrInvalid) {
		t.Fatal("разбор запроса", err)
	}
	r, err := reader.Find(ctx, v)
	if err != nil || len(r.Hits) != 1 || r.Hits[0].ID != id || r.Hits[0].Section != "Раздел" || len(r.Hits[0].Excerpt) == 0 || reads != 1 || r.Documents != pending.Documents+1 || r.Report.Changed != pending.Report.Changed-1 || r.Generation == pending.Generation {
		t.Fatal("поиск с фильтрами", r, reads, err)
	}
	number := r.Hits[0].BlockNo
	e, err := reader.Fragment(ctx, id, snapshot, number, search.MapVersion)
	if err != nil || !strings.Contains(e.Text, "Дисковая квота") || !strings.Contains(e.Before, "Раздел") || !strings.Contains(e.After, "Контекст") || reads != 2 {
		t.Fatal("проверка цитаты", e, reads, err)
	}
	if e, err := l.Fragment(ctx, id, snapshot+1, number, search.MapVersion); !errors.Is(err, store.ErrNotFound) || e.Text != "" {
		t.Fatal("нет снимка", e, err)
	}
	if _, err := l.Fragment(ctx, id, snapshot, 999, search.MapVersion); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("нет блока", err)
	}
	if _, err := l.Fragment(ctx, id, snapshot, number, "0"); !errors.Is(err, search.ErrChanged) {
		t.Fatal("версия разметки", err)
	}
	reader.objects = brokenReads{l.objects}
	if r, err := reader.Find(ctx, v); err != nil || len(r.Hits) != 0 || !r.Skipped {
		t.Fatal("непроверенный Markdown", r, err)
	}
	if e, err := reader.Fragment(ctx, id, snapshot, number, search.MapVersion); !errors.Is(err, search.ErrFile) || e.Text != "" {
		t.Fatal("непроверенная цитата", e, err)
	}
	var last source.ArticleID
	for n := 98001; n <= 98011; n++ {
		last, _ = publishForIndex(t, ctx, l, strconv.Itoa(n), 0, "Вебпоиск CI/CD")
		index(last)
	}
	if r, err := l.Find(ctx, url.Values{"q": {"Вебпоиск"}, "published_to": {"2024-12-31"}}); err != nil || len(r.Hits) != 1 || r.Hits[0].ID != id {
		t.Fatal("отсев статей без даты", r, err)
	}
	page := url.Values{"q": {"Вебпоиск CI/CD"}, "size": {"10"}}
	if r, err := l.find(ctx, url.Values{"q": {"Вебпоиск CI-CD"}}, 1); err != nil || len(r.Hits) != 0 || !r.Incomplete {
		t.Fatal("исчерпан бюджет на ложном кандидате", r, err)
	}
	first, err := l.Find(ctx, page)
	if err != nil || len(first.Hits) != 10 || !first.More || first.Hits[0].BlockNo != 0 || first.Incomplete {
		t.Fatal("первая страница", first, err)
	}
	page.Set("page", "2")
	page.Set("generation", first.Generation)
	if r, err := l.find(ctx, page, 12); err != nil || len(r.Hits) != 1 || r.Hits[0].ID != last || r.More || r.Changed || r.Incomplete {
		t.Fatal("вторая страница", r, err)
	}
	old, err := l.Snapshot(ctx, last, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, next := publishForIndex(t, ctx, l, "98011", old.ID, "Вебпоиск CI/CD")
	current, err := l.Snapshot(ctx, last, next)
	if err != nil || current.MD.Key == old.MD.Key || current.MD.SHA256 != old.MD.SHA256 {
		t.Fatal("нужны те же байты Markdown под новым ключом", err)
	}
	if e, err := l.Fragment(ctx, last, old.ID, 1, search.MapVersion); !errors.Is(err, search.ErrChanged) || e.Text != "" {
		t.Fatal("старая цитата при одинаковом Markdown", e, err)
	}
	if r, err := l.Find(ctx, page); err != nil || !r.Changed || len(r.Hits) != 0 {
		t.Fatal("страница до доставки нового снимка", r, err)
	}
	page.Del("generation")
	if r, err := l.Find(ctx, page); err != nil || len(r.Hits) != 0 || r.Report.Changed < 1 {
		t.Fatal("старая проекция видна до доставки события", r, err)
	}
	index(last)
	updated, err := l.Find(ctx, page)
	if err != nil || updated.Generation == first.Generation || len(updated.Hits) != 1 || updated.Hits[0].SnapshotID != next {
		t.Fatal("в выдаче нужен новый снимок", updated, err)
	}
	page.Set("generation", updated.Generation)
	page.Set("author", "Другой")
	if r, err := l.Find(ctx, page); err != nil || !r.Changed {
		t.Fatal("сменились фильтры", r, err)
	}
	page.Del("author")
	reader.objects = duringRead{l.objects, func() {
		if err := second.UpdateMetadata(ctx, id, 1, "Вебпоиск", "Автор"); err != nil {
			t.Fatal(err)
		}
	}}
	if r, err := reader.Find(ctx, v); err != nil || len(r.Hits) != 0 || !r.Changed {
		t.Fatal("правка при поиске", r, err)
	}
	if r, err := l.Find(ctx, page); err != nil || !r.Changed || len(r.Hits) != 0 {
		t.Fatal("устаревшая страница", r, err)
	}
	index(id)
	reader.objects = duringRead{l.objects, func() {
		publishForIndex(t, ctx, second, "98000", snapshot, "Другой текст")
	}}
	if e, err := reader.Fragment(ctx, id, snapshot, number, search.MapVersion); !errors.Is(err, search.ErrChanged) || e.Text != "" {
		t.Fatal("замена при открытии", e, err)
	}
	index(id)
	if _, err := l.Fragment(ctx, id, snapshot, number, search.MapVersion); !errors.Is(err, search.ErrChanged) {
		t.Fatal("старая редакция", err)
	}
	testWebSearchSites(t, ctx, l)
}

func testWebSearchSites(t *testing.T, ctx context.Context, l *Library) {
	t.Helper()
	var addresses []source.Address
	var sites []string
	for i := 0; i <= 100; i++ {
		a, err := source.Resolve(fmt.Sprintf("https://0notes-%03d.example/post", i))
		if err != nil {
			t.Fatal(err)
		}
		addresses = append(addresses, a)
		sites = append(sites, a.Adapter)
	}
	if _, err := l.AddArticles(ctx, addresses, fixtureTime); err != nil {
		t.Fatal(err)
	}
	if r, err := l.Find(ctx, nil); err != nil || !slices.Equal(r.Sites, sites[:100]) {
		t.Fatal("подсказки без запроса", r.Sites, err)
	}
	v := url.Values{"site": {sites[100]}}
	snapshot, err := l.Library(ctx)
	if err != nil {
		t.Fatal(err)
	}
	q, err := catalog.Parse(v)
	if err != nil {
		t.Fatal(err)
	}
	if p, err := catalog.New(snapshot.Articles, q, true).Select(q); err != nil || p.Total != 1 || p.Items[0].Original() != addresses[100].URL {
		t.Fatal("последний сайт в каталоге", p, err)
	}
	v.Set("q", "Вебпоиск")
	if r, err := l.Find(ctx, v); err != nil || !slices.Equal(r.Sites, sites) || len(r.Hits) != 0 {
		t.Fatal("последний сайт без Markdown", r, err)
	}
	if _, err := l.conn.Exec(ctx, `DELETE FROM public.articles WHERE adapter=ANY($1)`, sites); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Find(ctx, v); !errors.Is(err, store.ErrInvalid) {
		t.Fatal("удалена последняя статья сайта", err)
	}
}
