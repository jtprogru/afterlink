//go:build slice

package postgres

import (
	"fmt"
	"testing"
	"time"

	"github.com/jtprogru/afterlink/internal/article"
	"github.com/jtprogru/afterlink/internal/feeds"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

const (
	backupStart    int64 = 2208988800000 // 2040-01-01 UTC
	backupFeed           = "https://delivery.example/rss"
	backupImageURL       = "https://habrastorage.org/files/910000.png"
	previousHTML         = `<article data-article-id="900001"><h1>Проверка копии</h1><div id="post-content-body"><h2>Раздел</h2><p>Прежний контур</p><img src="` + backupImageURL + `"></div></article>`
	currentHTML          = `<article data-article-id="900001"><h1>Проверка копии</h1><a class="tm-user-info__username">Автор статьи</a><div id="post-content-body"><h2>Раздел</h2><p>Текущий контур</p></div></article>`
	checkpointHTML       = `<article data-article-id="910000"><h1>Из выпуска</h1><div id="post-content-body"><p>Иллюстрация</p><img src="` + backupImageURL + `"></div></article>`
	backupSchedule       = backupStart + 620000
	scheduled            = backupSchedule + 60000
	backupRetry          = backupSchedule + 3600000
)

func rehearsalCheck(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func rehearsalAddress(t *testing.T, n int) source.Address {
	t.Helper()
	a, err := source.Resolve(fmt.Sprintf("https://habr.com/ru/articles/%d/", n))
	rehearsalCheck(t, err)
	return a
}

func backupLibrary(t *testing.T) *Library {
	t.Helper()
	l, err := Open(t.Context(), connectSlice(t, t.Context()), sliceBucket(t, "afterlink-slice"))
	rehearsalCheck(t, err)
	return l
}

func seedBackupInbox(t *testing.T, l *Library) {
	t.Helper()
	ctx := t.Context()
	now := backupStart
	for _, prefix := range []string{"/ru/", "/ru/articles/"} {
		id, err := feeds.CreateSource(ctx, l, store.SourceInput{Name: "Раздел " + prefix, HomeURL: "https://habr.com/", Host: "habr.com", PathPrefix: prefix, FeedURL: backupFeed, IntervalMinutes: 5}, now)
		rehearsalCheck(t, err)
		var sub, rev int64
		rehearsalCheck(t, l.conn.QueryRow(ctx, `SELECT subscription_id,f.revision FROM subscriptions JOIN feeds f USING(feed_id) WHERE source_id=$1`, id).Scan(&sub, &rev))
		rehearsalCheck(t, l.ChangeSubscription(ctx, sub, rev, "enable", now))
	}
	clock := func() time.Time { return time.UnixMilli(now) }
	issue := func(first, last int, prefix string) {
		t.Helper()
		lease, err := l.ClaimFeed(ctx, 1, 0, clock, time.Minute, 3)
		rehearsalCheck(t, err)
		if len(lease.Scopes) != 2 || lease.Direct != (now != backupStart) {
			t.Fatal("состав подписок", now)
		}
		until, err := l.FeedGate(lease).Reserve(ctx, feeds.PollGroups(lease.Host, lease.Scopes), func() int64 { return now }, 5000)
		if err != nil || until != 0 {
			t.Fatal("допуск ленты", until, err)
		}
		batch := store.FeedIssue{Format: "RSS", Read: last - first + 1}
		for i := first; i <= last; i++ {
			a := rehearsalAddress(t, i)
			identity := store.ArticleIdentity(a)
			batch.Candidates = append(batch.Candidates, store.FeedCandidate{
				Key: prefix + a.ExternalKey, Address: a, URL: a.URL, Matches: lease.Scopes,
				Identity: identity, Digest: feeds.Digest(identity),
				Meta: source.Metadata{Title: "Выпуск " + a.ExternalKey, Author: "Автор из ленты"},
			})
		}
		_, _, err = l.AcceptFeed(ctx, lease, clock, batch)
		rehearsalCheck(t, err)
	}
	issue(900000, 900000, "guid:")
	now += 300000
	if id, added, err := l.CreateFeed(ctx, "Общая", backupFeed, 5, &now); err != nil || id != 1 || !added {
		t.Fatal("прямая подписка", id, added, err)
	}
	issue(900001, 900021, "guid:")
	rehearsalCheck(t, l.DecideDiscovery(ctx, 1, "new", "save", now+1))
	rehearsalCheck(t, l.DecideDiscovery(ctx, 2, "new", "skip", now+2))
	rehearsalCheck(t, l.SetReaction(ctx, 2, "none", "like"))
	now += 300000
	issue(900001, 900001, "guid:alias-")
}

func checkBackupInbox(t *testing.T, l *Library, id source.ArticleID) {
	t.Helper()
	ctx := t.Context()
	direct, err := l.Feeds(ctx)
	if err != nil || len(direct) != 1 || direct[0].ID != 1 || direct[0].SubscriptionID != 3 || direct[0].State != "active" || direct[0].Format != "RSS" || direct[0].IntervalMinutes != 5 {
		t.Fatal("общая лента", err)
	}
	for sub := int64(1); sub <= 3; sub++ {
		filter := store.InboxFilter{Page: 1, State: "all", Sort: "seen", SubscriptionID: sub}
		page, err := l.Inbox(ctx, filter)
		if err != nil || !page.More || len(page.Items) != 20 || len(page.Subscriptions) != 3 {
			t.Fatal("первая страница находок", sub, err)
		}
		for i, item := range page.Items {
			if item.ID != int64(21-i) || len(item.Feeds) != 3 || item.ArticleID != "" || i < 19 && item.Decision != "new" {
				t.Fatalf("дубль или потеря происхождения на позиции %d", i+1)
			}
		}
		if item := page.Items[19]; item.Decision != "skipped" || item.Reaction != "like" {
			t.Fatal("утрачено решение или отметка")
		}
		filter.Page++
		page, err = l.Inbox(ctx, filter)
		if err != nil || page.Page != 2 || page.More || len(page.Items) != 1 {
			t.Fatal("вторая страница находок", sub, err)
		}
		saved := page.Items[0]
		if saved.ID != 1 || saved.ArticleID != id || saved.Decision != "saved" || !saved.Local || len(saved.Feeds) != 3 {
			t.Fatal("утрачена сохранённая находка", sub)
		}
		for _, origin := range saved.Feeds {
			if origin.FirstSeen != backupStart+300000 || origin.LastSeen != backupStart+600000 {
				t.Fatal("изменено время происхождения", origin)
			}
		}
	}
	var ok bool
	rehearsalCheck(t, l.conn.QueryRow(ctx, `SELECT
		(SELECT url=$1 AND url_digest=$2 AND lease_token IS NULL AND lease_until IS NULL FROM public.feeds WHERE feed_id=1)
		AND (SELECT count(*)=2 FROM public.sources)
		AND (SELECT count(*)=3 AND bool_and(state='active' AND baseline_at=CASE WHEN source_id IS NULL THEN $3::bigint+300000 ELSE $3 END) FROM public.subscriptions WHERE feed_id=1)
		AND (SELECT count(*)=22 FROM public.feed_seen WHERE feed_id=1)
		AND (SELECT count(*)=65 FROM public.subscription_seen WHERE feed_id=1)
		AND (SELECT count(*)=23 FROM public.feed_keys WHERE feed_id=1)
		AND (SELECT count(*)=63 FROM public.discovery_origins WHERE feed_id=1)
		AND (SELECT count(*)=2 FROM public.subscription_seen LEFT JOIN public.discoveries USING(identity_digest) WHERE discovery_id IS NULL AND subscription_id IN (1,2))
		AND (SELECT count(*)=2 FROM public.feed_keys WHERE feed_id=1 AND identity_digest=$4 AND item_key_digest IN ($5,$6))`, backupFeed, feeds.Digest(backupFeed), backupStart, feeds.Digest(store.ArticleIdentity(rehearsalAddress(t, 900001))), feeds.Digest("guid:900001"), feeds.Digest("guid:alias-900001")).Scan(&ok))
	if !ok {
		t.Fatal("границы, ключи или происхождения")
	}
}

func TestBackupFixture(t *testing.T) {
	ctx := t.Context()
	conn, bucket := connectSlice(t, ctx), sliceBucket(t, "afterlink-slice")
	rehearsalCheck(t, Init(ctx, conn, bucket))
	l, err := Open(ctx, conn, bucket)
	rehearsalCheck(t, err)
	seedBackupInbox(t, l)
	manual := rehearsalAddress(t, 900001)
	id := manual.ArticleID()
	reserve := func(j Job, now int64) {
		t.Helper()
		until, err := l.PageGate(j, 1).Reserve(ctx, []string{"habr.com"}, func() int64 { return now }, 5000)
		if err != nil || until != 0 {
			t.Fatal("допуск статьи", until, err)
		}
	}
	checkpoint := func(j Job, addr source.Address, raw string, red uint8) Job {
		t.Helper()
		doc, err := source.Extract(ctx, addr, []byte(raw))
		rehearsalCheck(t, err)
		j, err = l.CheckpointHTML(ctx, j, []byte(raw), doc.Meta)
		rehearsalCheck(t, err)
		rehearsalCheck(t, l.SaveImage(ctx, j, article.ImageHash(backupImageURL), chart(t, red), "image/png"))
		return j
	}
	j, err := l.StartDownload(ctx, id, 0)
	rehearsalCheck(t, err)
	reserve(j, backupSchedule-10000)
	j = checkpoint(j, manual, previousHTML, 1)
	md, _, err := l.convert(ctx, id, []byte(previousHTML))
	rehearsalCheck(t, err)
	rehearsalCheck(t, l.StageMarkdown(ctx, j, md, false))
	first, err := l.Publish(ctx, j)
	rehearsalCheck(t, err)
	current, err := l.SaveBrowserHTML(ctx, id, first, []byte(currentHTML))
	rehearsalCheck(t, err)
	checkBackupInbox(t, l, id)
	rehearsalCheck(t, l.EnableSchedule(ctx, store.Schedule{Period: 1, Cap: 1, Zone: "UTC"}, backupSchedule))
	addresses := make([]source.Address, 500)
	for i := range addresses {
		addresses[i] = rehearsalAddress(t, 910000+i)
	}
	_, err = l.AddArticles(ctx, addresses, backupSchedule)
	rehearsalCheck(t, err)
	failed, err := l.StartDownload(ctx, addresses[1].ArticleID(), 0)
	rehearsalCheck(t, err)
	reserve(failed, backupSchedule)
	rehearsalCheck(t, l.FailDownload(ctx, failed, "unavailable", &store.PageCheck{Message: "HTTP 404", Unavailable: true}))
	delayed, err := l.StartDownload(ctx, addresses[2].ArticleID(), 0)
	rehearsalCheck(t, err)
	reserve(delayed, backupSchedule+5000)
	if cancelled, err := l.DeferDownload(ctx, delayed, backupRetry, "", 0, &store.PageCheck{Message: "HTTP 503"}); err != nil || cancelled {
		t.Fatal("повтор после 503", cancelled, err)
	}
	if reason, err := l.Tick(ctx, scheduled); err != nil || reason != "scheduled" {
		t.Fatal("партия по расписанию", reason, err)
	}
	work, ok, err := l.ClaimWork(ctx, scheduled)
	if err != nil || !ok || work.JobID != 5 {
		t.Fatal("задание из партии", work.JobID, err)
	}
	reserve(work.Publication, scheduled)
	checkpoint(work.Publication, addresses[0], checkpointHTML, 2)
	_, err = l.QueueArticle(ctx, id, "refresh", 0, current)
	rehearsalCheck(t, err)
	// Время снимков назначает сервер. Фиксируем его для точной сверки на новой паре.
	_, err = conn.Exec(ctx, `UPDATE public.snapshots SET created_at=$1::timestamptz + id * interval '1 millisecond'`, time.UnixMilli(backupStart))
	rehearsalCheck(t, err)
	lease, err := l.ClaimFeed(ctx, 1, 0, func() time.Time { return time.UnixMilli(backupStart + 900000) }, time.Minute, 3)
	if err != nil || lease.Token == "" {
		t.Fatal("аренда общей ленты перед копированием", err)
	}
	// При восстановлении старые аренды отзываются, но срок и число попыток не сбрасываются.
	_, err = l.UpdateIndex(ctx)
	rehearsalCheck(t, err)
	tag, err := conn.Exec(ctx, `UPDATE public.outbox SET delivered_at=NULL,attempts=4,token='old',lease_until='2040-01-02 UTC',next_at='2040-01-01 UTC' WHERE snapshot_id=$1 AND delivered_at IS NOT NULL`, current)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatal("событие публикации", err)
	}
}
