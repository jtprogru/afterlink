//go:build slice

package postgres

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/url"
	"slices"
	"strconv"
	"testing"

	"github.com/jtprogru/afterlink/internal/feeds"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

func directSubscriptionID(t *testing.T, l *Library, feed int64) int64 {
	t.Helper()
	rows, err := l.Feeds(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range rows {
		if f.ID == feed && f.SubscriptionID > 0 {
			return f.SubscriptionID
		}
	}
	t.Fatalf("нет прямой подписки для ленты №%d", feed)
	return 0
}

func testInboxReader(t *testing.T, ctx context.Context, l *Library) {
	t.Helper()
	if _, err := l.Inbox(ctx, store.InboxFilter{}); !errors.Is(err, store.ErrInvalid) {
		t.Fatal("неверный фильтр", err)
	}
	// Редакция 98001 уже проиндексирована в testWebSearch.
	indexed, _ := source.Resolve("https://habr.com/ru/articles/98001/")
	waiting, _ := source.Resolve("https://habr.com/ru/articles/98999/")
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := l.conn.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO public.articles(id,adapter,external_key,url,seq,origin,initial_metadata)
		SELECT $1,$2,$3,$4,max(seq)+1,'inbox',$5 FROM public.articles`, waiting.ArticleID(), waiting.Adapter, waiting.ExternalKey, waiting.URL, source.Metadata{Title: "До снимка", Author: "Автор"})
	defer exec(`DELETE FROM public.articles WHERE id=$1`, waiting.ArticleID())
	var ids, discoveries []int64
	defer func() {
		exec(`DELETE FROM public.discovery_origins WHERE discovery_id=ANY($1)`, discoveries)
		exec(`DELETE FROM public.discoveries WHERE discovery_id=ANY($1)`, discoveries)
		exec(`DELETE FROM public.subscriptions WHERE feed_id=ANY($1) AND source_id IS NULL`, ids)
		exec(`DELETE FROM public.feeds WHERE feed_id=ANY($1)`, ids)
	}()
	// nextval не откатывается: номер первой ленты будет номером второй подписки.
	exec(`BEGIN; INSERT INTO public.feeds(host,url_digest,url,interval_minutes)
		VALUES ('reader.example',repeat('a',64),'https://reader.example/rollback',30); ROLLBACK`)
	const name = "Хабр, тест"
	for i, label := range []string{name, name, ""} {
		id, inserted, err := l.AddFeed(ctx, label, fmt.Sprintf("https://reader.example/rss/%d?token=hidden", i), 30)
		if err != nil || !inserted {
			t.Fatal("подписка", err)
		}
		ids = append(ids, id)
	}
	first, retired, unnamed := directSubscriptionID(t, l, ids[0]), directSubscriptionID(t, l, ids[1]), directSubscriptionID(t, l, ids[2])
	if first == ids[0] || retired != ids[0] {
		t.Fatal("ожидали расхождение номеров после отката")
	}
	if err := l.ControlFeed(ctx, ids[1], 1, "retire", 100); err != nil {
		t.Fatal(err)
	}
	add := func(identity, raw, title, decision string, published, article any, subscription int64) int64 {
		t.Helper()
		var id int64
		err := l.conn.QueryRow(ctx, `INSERT INTO public.discoveries(identity,identity_digest,url,title,author,published_at,first_seen_at,last_seen_at,decision,article_id)
			VALUES($1,$2,$3,$4,'Ёж',$5,10,30,$6,$7) RETURNING discovery_id`, identity, feeds.Digest(identity), raw, title, published, decision, article).Scan(&id)
		if err != nil {
			t.Fatal(err)
		}
		discoveries = append(discoveries, id)
		exec(`INSERT INTO public.discovery_origins(discovery_id,subscription_id,feed_id,first_seen_at,last_seen_at)
			SELECT $1,subscription_id,feed_id,10,20 FROM public.direct_feeds WHERE subscription_id=$2`, id, subscription)
		return id
	}
	d := add(store.ArticleIdentity(indexed), indexed.URL, "Из ленты", "skipped", "2025-01-02T00:00:00+05:00", indexed.ArticleID(), first)
	add(store.ArticleIdentity(waiting), waiting.URL, "До снимка", "saved", "2025-01-01T22:00:00Z", waiting.ArticleID(), first)
	v := url.Values{"q": {"Вебпоиск"}, "subscription_id": {strconv.FormatInt(retired, 10)}}
	before, err := l.Find(ctx, v)
	if err != nil || len(before.Hits) != 0 {
		t.Fatal("подписка без связей", before, err)
	}
	exec(`INSERT INTO public.discovery_origins(discovery_id,subscription_id,feed_id,first_seen_at,last_seen_at)
		SELECT $1,subscription_id,feed_id,15,30 FROM public.direct_feeds WHERE subscription_id=$2`, d, retired)
	found, err := l.Find(ctx, v)
	if err != nil || len(found.Hits) != 1 || found.Hits[0].ID != indexed.ArticleID() || found.Generation == before.Generation || found.Documents != before.Documents {
		t.Fatal("новая связь без переиндексации", found, err)
	}
	v.Set("generation", before.Generation)
	if stale, err := l.Find(ctx, v); err != nil || !stale.Changed || len(stale.Hits) != 0 {
		t.Fatal("изменилась выборка по подписке", stale, err)
	}
	links := []store.LibrarySubscription{{ID: first, Name: name}, {ID: retired, Name: name}}
	catalog, err := l.Library(ctx)
	if err != nil || !slices.Equal(found.Hits[0].Subscriptions, links) || !slices.Equal(found.Subscriptions, catalog.Subscriptions) || !slices.Contains(catalog.Subscriptions, store.LibrarySubscription{ID: unnamed, Name: "reader.example"}) {
		t.Fatal("подписка без названия", err)
	}
	for _, a := range []source.Address{indexed, waiting} {
		origin, title, subs := "manual", "Вебпоиск CI/CD", links
		if a == waiting {
			origin, title, subs = "inbox", "До снимка", links[:1]
		}
		c, err := l.Card(ctx, a.ArticleID())
		if err != nil || c.Origin != origin || c.Meta.Title != title || !slices.Equal(c.Subscriptions, subs) {
			t.Fatal("карточка", c, err)
		}
		i := slices.IndexFunc(catalog.Articles, func(row store.LibraryRow) bool { return row.ID == a.ArticleID() })
		if i < 0 || catalog.Articles[i].Origin != origin || catalog.Articles[i].Title != title || !slices.Equal(catalog.Articles[i].Subscriptions, subs) {
			t.Fatal("каталог", a)
		}
	}
	inbox := func(f store.InboxFilter) store.InboxPage {
		t.Helper()
		p, err := l.Inbox(ctx, f)
		if err != nil || !slices.Equal(p.Subscriptions, catalog.Subscriptions) {
			t.Fatal("подписки в найденном", p, err)
		}
		return p
	}
	f := store.InboxFilter{State: "saved", Sort: "published", SubscriptionID: first, Query: "ёЖ", Page: 1}
	p := inbox(f)
	if !p.Reactions {
		t.Fatal("новая установка без оценок")
	}
	if len(p.Items) != 2 || p.Items[0].ArticleID != waiting.ArticleID() || p.Items[0].Local || !p.Items[1].Local || !p.Items[1].Supported || p.Items[1].Decision != "skipped" {
		t.Fatal("порядок дат со смещением и приоритет связи со статьёй", p)
	}
	f.SubscriptionID = retired
	p = inbox(f)
	want := []store.DiscoveryOrigin{{LibrarySubscription: links[0], FirstSeen: 10, LastSeen: 20}, {LibrarySubscription: links[1], FirstSeen: 15, LastSeen: 30}}
	if len(p.Items) != 1 || !slices.Equal(p.Items[0].Feeds, want) {
		t.Fatal("фильтр не скрывает другие ленты", p)
	}
	if err := l.SetReaction(ctx, d, "none", "like"); err != nil {
		t.Fatal(err)
	}
	v.Set("generation", found.Generation)
	if same, err := l.Find(ctx, v); err != nil || same.Generation != found.Generation || len(same.Hits) != 1 {
		t.Fatal("оценка поменяла поиск", err)
	}
	f.Reaction = "like"
	if p := inbox(f); len(p.Items) != 1 || p.Items[0].Reaction != "like" {
		t.Fatal("оценка на отписанной ленте", p)
	}
	f.Reaction = ""
	f.State = "skipped"
	if p := inbox(f); len(p.Items) != 0 {
		t.Fatal("статья осталась в пропущенных", p)
	}
	const skipped = "https://reader.example/skipped"
	skipID := add("url:"+skipped, skipped, "Пропуск", "skipped", nil, nil, retired)
	f.State, f.Sort = "all", "source"
	if p := inbox(f); len(p.Items) != 2 || p.Items[0].ID != d || p.Items[1].ID != skipID {
		t.Fatal("порядок по первой из одноимённых лент", p)
	}
	start := len(discoveries)
	for i := range 21 {
		raw := fmt.Sprintf("https://habr.com/ru/hubs/%d/", i)
		add("url:"+raw, raw, "Без адаптера", "new", nil, nil, unnamed)
	}
	f = store.InboxFilter{Query: "БЕЗ", State: "new", Sort: "seen", SubscriptionID: unnamed, Page: 1}
	if p := inbox(f); !p.More || len(p.Items) != 20 || p.Items[0].Supported || p.Items[0].ID != discoveries[len(discoveries)-1] {
		t.Fatal("первая страница", p)
	}
	oldest := discoveries[start]
	if err := l.DecideDiscovery(ctx, oldest, "new", "save", fixtureTime); !errors.Is(err, store.ErrInvalid) {
		t.Fatal("сохранение без адаптера", err)
	}
	if err := l.SetReaction(ctx, oldest, "none", "dislike"); err != nil {
		t.Fatal(err)
	}
	f.Reaction = "dislike"
	if p := inbox(f); p.More || len(p.Items) != 1 || p.Items[0].ID != oldest || p.Items[0].Supported {
		t.Fatal("фильтрация до пагинации без адаптера", p)
	}
	f.Reaction = "none"
	if p := inbox(f); p.More || len(p.Items) != 20 {
		t.Fatal("без отметки", p)
	}
	f.Reaction = "bogus"
	if _, err := l.Inbox(ctx, f); !errors.Is(err, store.ErrInvalid) {
		t.Fatal(err)
	}
	f.Reaction = ""
	f.Page, f.Sort = 99, "source"
	if p := inbox(f); p.Page != 2 || p.More || len(p.Items) != 1 || p.Items[0].ID != discoveries[start] {
		t.Fatal("устаревшая страница", p)
	}
	f.Query, f.Page = "", math.MaxInt
	if p := inbox(f); p.Page != 2 || p.More || len(p.Items) != 1 || p.Items[0].ID != discoveries[start] {
		t.Fatal("переполнение номера страницы", p)
	}
	// Без связи видны только находки, намеренно сохранённые при удалении подписки.
	exec(`DELETE FROM public.discovery_origins WHERE discovery_id=ANY($1)`, []int64{oldest, skipID})
	exec(`UPDATE public.discoveries SET origin_removed=true WHERE discovery_id=$1`, oldest)
	for _, sort := range []string{"seen", "published", "source"} {
		for _, state := range []string{"new", "all"} {
			filter := store.InboxFilter{State: state, Sort: sort, Page: 1, Query: "БЕЗ", Reaction: "dislike"}
			page := inbox(filter)
			if len(page.Items) != 1 || page.Items[0].ID != oldest || !page.Items[0].OriginRemoved || page.Items[0].Feeds == nil || len(page.Items[0].Feeds) != 0 {
				t.Fatal("потеряна находка без подписок", sort, state, page)
			}
			filter.SubscriptionID = unnamed
			if len(inbox(filter).Items) != 0 {
				t.Fatal("находка попала в фильтр подписки")
			}
		}
	}
	if p := inbox(store.InboxFilter{State: "new", Sort: "source", Page: 2, Query: "Без адаптера"}); len(p.Items) != 1 || p.Items[0].ID != oldest {
		t.Fatal("находка без подписки должна идти последней", p)
	}
	if p := inbox(store.InboxFilter{State: "skipped", Sort: "source", Page: 1, Query: "Пропуск"}); len(p.Items) != 0 {
		t.Fatal("показана повреждённая находка без флага")
	}
	v.Del("generation")
	reader := *l
	reader.objects = duringRead{l.objects, func() {
		if err := l.EditFeed(ctx, ids[0], 1, "Новое имя", 30); err != nil {
			t.Fatal(err)
		}
	}}
	if r, err := reader.Find(ctx, v); err != nil || !r.Changed || len(r.Hits) != 0 {
		t.Fatal("переименование при проверке Markdown", r, err)
	}
}
