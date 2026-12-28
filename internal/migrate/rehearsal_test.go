//go:build slice

package migrate

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/url"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jtprogru/afterlink/internal/archive"
	"github.com/jtprogru/afterlink/internal/article"
	"github.com/jtprogru/afterlink/internal/feeds"
	"github.com/jtprogru/afterlink/internal/httpclient"
	"github.com/jtprogru/afterlink/internal/pgconfig"
	"github.com/jtprogru/afterlink/internal/postgres"
	"github.com/jtprogru/afterlink/internal/search"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
	"github.com/jtprogru/afterlink/internal/worker"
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

const rehearsalStart int64 = 2208988800000 // 2040-01-01 UTC
const rehearsalFeed = "https://delivery.example/rss"

// Два пересекающихся правила видят одну и ту же публикацию. Первая запись
// остаётся только в начальной границе, у сохранённой затем меняется GUID.
func rehearsalInbox(t *testing.T, s *store.Store) source.ArticleID {
	t.Helper()
	ctx := t.Context()
	for _, prefix := range []string{"/ru/", "/ru/articles/"} {
		_, err := s.RegisterSource(ctx, store.SourceInput{Name: "Раздел " + prefix, Host: "habr.com", HomeURL: "https://habr.com" + prefix, PathPrefix: prefix, FeedURL: rehearsalFeed, IntervalMinutes: 5})
		rehearsalCheck(t, err)
	}
	for id := int64(1); id <= 2; id++ {
		rehearsalCheck(t, s.ChangeSubscription(ctx, id, id+1, "enable", rehearsalStart))
	}
	issue := func(ms int64, first, last int, prefix string) {
		t.Helper()
		clock := func() time.Time { return time.UnixMilli(ms) }
		lease, err := s.ClaimFeed(ctx, 1, 0, clock, time.Minute, 3)
		rehearsalCheck(t, err)
		if lease.Token == "" || len(lease.Scopes) != 2 {
			t.Fatal("не выданы обе подписки")
		}
		batch := store.FeedIssue{Format: "RSS", Read: last - first + 1}
		for i := first; i <= last; i++ {
			a := rehearsalAddress(t, i)
			identity := store.ArticleIdentity(a)
			batch.Candidates = append(batch.Candidates, store.FeedCandidate{Key: prefix + a.ExternalKey, Address: a, URL: a.URL,
				Identity: identity, Digest: feeds.Digest(identity), Matches: lease.Scopes, Meta: source.Metadata{Title: "Выпуск " + a.ExternalKey, Author: "Автор из ленты"}})
		}
		_, _, err = s.AcceptFeed(ctx, lease, clock, batch)
		rehearsalCheck(t, err)
	}
	issue(rehearsalStart, 900000, 900000, "guid:")
	issue(rehearsalStart+300000, 900001, 900021, "guid:")
	rehearsalCheck(t, s.DecideDiscovery(ctx, 1, "new", "save", rehearsalStart+300001))
	rehearsalCheck(t, s.DecideDiscovery(ctx, 2, "new", "skip", rehearsalStart+300002))
	issue(rehearsalStart+600000, 900001, 900001, "guid:alias-")
	return rehearsalAddress(t, 900001).ArticleID()
}

func checkRehearsalInbox(t *testing.T, l *postgres.Library, id source.ArticleID) {
	t.Helper()
	ctx := t.Context()
	all, err := l.Feeds(ctx)
	rehearsalCheck(t, err)
	if len(all) != 1 || all[0].ID != 1 || all[0].State != "paused" || all[0].Name != "" || all[0].Format != "RSS" || all[0].IntervalMinutes != 5 {
		t.Fatal("общая лента не сведена к одной подписке на паузе")
	}
	filter := store.InboxFilter{Page: 1, State: "all", Sort: "seen", SubscriptionID: 1}
	page, err := l.Inbox(ctx, filter)
	rehearsalCheck(t, err)
	if !page.More || len(page.Items) != 20 || len(page.Subscriptions) != 1 {
		t.Fatal("первая страница находок", len(page.Items))
	}
	// При одинаковом first_seen_at порядок обратен ID; смена GUID его не меняет.
	if skipped := page.Items[19]; skipped.ID != 2 || skipped.Decision != "skipped" || skipped.ArticleID != "" {
		t.Fatal("потеряно решение пропустить")
	}
	for i, item := range page.Items[:19] {
		if item.ID != int64(21-i) || item.Decision != "new" || len(item.Feeds) != 1 || item.Feeds[0].ID != 1 {
			t.Fatalf("дубль или потеря происхождения на позиции %d", i+1)
		}
	}
	filter.Page++
	page, err = l.Inbox(ctx, filter)
	rehearsalCheck(t, err)
	if page.Page != 2 || page.More || len(page.Items) != 1 {
		t.Fatal("вторая страница находок")
	}
	saved := page.Items[0]
	if saved.ID != 1 || saved.ArticleID != id || saved.Decision != "saved" || !saved.Local || len(saved.Feeds) != 1 || saved.Feeds[0].ID != 1 ||
		saved.Feeds[0].FirstSeen != rehearsalStart+300000 || saved.Feeds[0].LastSeen != rehearsalStart+600000 {
		t.Fatal("не сохранены решение, привязка или сроки происхождения")
	}

	cfg, _, err := pgconfig.Config("afterlink", false)
	rehearsalCheck(t, err)
	conn, err := pgx.ConnectConfig(ctx, cfg)
	rehearsalCheck(t, err)
	defer func() { _ = conn.Close(context.Background()) }()
	var ok bool
	rehearsalCheck(t, conn.QueryRow(ctx, `SELECT
		(SELECT url=$1 AND url_digest=$2 AND lease_token IS NULL FROM public.feeds WHERE feed_id=1)
		AND NOT EXISTS(SELECT FROM public.sources)
		AND (SELECT subscription_id=1 AND source_id IS NULL AND state='paused' FROM public.subscriptions WHERE feed_id=1)
		AND (SELECT count(*)=22 FROM public.feed_seen WHERE feed_id=1)
		AND (SELECT count(*)=22 FROM public.subscription_seen WHERE feed_id=1 AND subscription_id=1)
		AND (SELECT count(*)=23 FROM public.feed_keys WHERE feed_id=1)
		AND (SELECT count(*)=21 FROM public.discovery_origins WHERE feed_id=1 AND subscription_id=1)
		AND EXISTS (SELECT FROM public.feed_seen WHERE feed_id=1 AND identity_digest=$3 AND first_seen_at IS NULL AND last_seen_at IS NULL)
		AND (SELECT count(*)=2 FROM public.feed_keys WHERE feed_id=1 AND identity_digest=$4 AND item_key_digest IN ($5,$6))`,
		rehearsalFeed, feeds.Digest(rehearsalFeed), feeds.Digest(store.ArticleIdentity(rehearsalAddress(t, 900000))),
		feeds.Digest(store.ArticleIdentity(rehearsalAddress(t, 900001))), feeds.Digest("guid:900001"), feeds.Digest("guid:alias-900001")).Scan(&ok))
	if !ok {
		t.Fatal("потеряны граница, отпечатки ключей или связи")
	}
}

func TestMigrationRehearsal(t *testing.T) {
	rehearsal(t, sourceDir(t), false)
}

func TestCompareFixture(t *testing.T) {
	dir := os.Getenv("AFTERLINK_COMPARE_DIR")
	if dir == "" {
		t.Skip("только make storage-compare")
	}
	rehearsalCheck(t, store.Init(t.Context(), dir))
	rehearsal(t, dir, true)
}

func rehearsal(t *testing.T, dir string, compare bool) {
	ctx := t.Context()
	s, err := store.Open(ctx, dir, false)
	rehearsalCheck(t, err)
	defer func() {
		if s != nil {
			_ = s.Close()
		}
	}()
	id := rehearsalInbox(t, s)
	ms := rehearsalStart + 601000
	clock := func() time.Time { return time.UnixMilli(ms) }
	w := worker.New(s, &httpclient.Client{Store: s, Now: clock, Policy: httpclient.DefaultPolicy(), Transport: noPublisher{t}})
	for _, phrase := range []string{"Прежний контур", "Текущий контур"} {
		raw := `<article data-article-id="900001"><h1>Проверка переноса</h1><div id="post-content-body"><h2>Раздел</h2><p>` + phrase + `</p></div></article>`
		h, err := archive.Put(ctx, dir, id, "html", "manual", []byte(raw))
		rehearsalCheck(t, err)
		rehearsalCheck(t, s.EnqueueBrowser(ctx, h, ms))
		_, err = w.Once(ctx)
		rehearsalCheck(t, err)
		ms++
	}
	manual, err := s.Card(ctx, id)
	rehearsalCheck(t, err)
	if !manual.ManualPair || len(manual.History) != 3 || len(manual.Subscriptions) != 2 || manual.Meta.Author != "Автор из ленты" || manual.Current.Meta.Author != "" {
		t.Fatal("нужны две ручные редакции, первоначальный HTML и два происхождения")
	}
	rehearsalCheck(t, s.EnableSchedule(ctx, store.Schedule{Period: 1, Cap: 1, Zone: "UTC"}, ms))
	addresses := make([]source.Address, 500)
	for i := range addresses {
		addresses[i] = rehearsalAddress(t, 910000+i)
	}
	if compare {
		addresses = addresses[:499]
	}
	added, err := s.AddArticles(ctx, addresses, ms)
	rehearsalCheck(t, err)
	if compare {
		// Больше одной страницы, с разным числом совпадений в каждой статье.
		for i := 10; i < 61; i++ {
			raw := fmt.Sprintf(`<article data-article-id="%d"><h1>Том %d</h1><div id="post-content-body"><p>%s</p></div></article>`, 910000+i, i, strings.Repeat("Многотомник ", i%3+1))
			h, err := archive.Put(ctx, dir, added[i].ID, "html", "manual", []byte(raw))
			rehearsalCheck(t, err)
			rehearsalCheck(t, s.EnqueueBrowser(ctx, h, ms))
			_, err = w.Once(ctx)
			rehearsalCheck(t, err)
			ms++
		}
		_, err = search.Rebuild(ctx, s)
		rehearsalCheck(t, err)
		// Новая ссылка без Markdown не меняет документы, но отчёт FTS5 уже отстаёт.
		_, _, err = s.AddArticle(ctx, rehearsalAddress(t, 910499), ms)
		rehearsalCheck(t, err)
	}
	claim := func(id source.ArticleID) store.Job {
		t.Helper()
		j, err := s.Claim(ctx, clock)
		rehearsalCheck(t, err)
		if j.ArticleID != id || j.Token == "" {
			t.Fatal("не выдано ожидаемое задание")
		}
		rehearsalCheck(t, s.Write(ctx, func(tx *sql.Tx) error { return store.AuthorizeJob(ctx, tx, j, true, ms) }))
		return j
	}
	failed, err := s.Enqueue(ctx, added[1].ID, "process", 0, 0, ms)
	rehearsalCheck(t, err)
	rehearsalCheck(t, s.FailDownload(ctx, claim(added[1].ID), "HTTP 404", true, false, clock))
	delayed, err := s.Enqueue(ctx, added[2].ID, "process", 0, 0, ms)
	rehearsalCheck(t, err)
	next := ms + 3600000
	waiting := claim(added[2].ID)
	delayedAt := ms + 1000
	rehearsalCheck(t, s.Retry(ctx, waiting, "HTTP 503", next, func() time.Time { return time.UnixMilli(delayedAt) }))
	ms += 60000
	if reason, err := s.Tick(ctx, ms); err != nil || reason != "scheduled" {
		t.Fatal("партия по расписанию", reason, err)
	}
	// Остановка между привязкой иллюстрации и публикацией Markdown.
	j := claim(added[0].ID)
	const imageURL = "https://habrastorage.org/files/910000.png"
	raw := []byte(`<article data-article-id="910000"><h1>Из выпуска</h1><div id="post-content-body"><p>Иллюстрация</p><img src="` + imageURL + `"></div></article>`)
	doc, err := source.Extract(ctx, j.Address, raw)
	rehearsalCheck(t, err)
	h, err := archive.Put(ctx, dir, j.ArticleID, "html", "auto", raw)
	rehearsalCheck(t, err)
	rehearsalCheck(t, s.Checkpoint(ctx, &j, h, doc.Meta, clock))
	var pngData bytes.Buffer
	rehearsalCheck(t, png.Encode(&pngData, image.NewGray(image.Rect(0, 0, 1, 1))))
	img, err := archive.Put(ctx, dir, j.ArticleID, "img", "", pngData.Bytes())
	rehearsalCheck(t, err)
	hash := article.ImageHash(imageURL)
	rehearsalCheck(t, s.BindImage(ctx, j, hash, img, "image/png", clock))
	previous := img
	pngData.Reset()
	rehearsalCheck(t, png.Encode(&pngData, image.NewGray(image.Rect(0, 0, 2, 2))))
	img, err = archive.Put(ctx, dir, j.ArticleID, "img", "", pngData.Bytes())
	rehearsalCheck(t, err)
	rehearsalCheck(t, s.BindImage(ctx, j, hash, img, "image/png", clock))
	// У этого задания ещё нет HTML: после переноса оно должно создать новый артефакт.
	refresh, err := s.Enqueue(ctx, id, "refresh", 0, 0, ms)
	rehearsalCheck(t, err)
	sourceJobs, err := s.Processing(ctx, 1, ms)
	rehearsalCheck(t, err)
	var before bytes.Buffer
	if n, err := s.ExportArticles(ctx, &before); err != nil || n != 501 {
		t.Fatal("исходный экспорт", n, err)
	}
	rehearsalCheck(t, s.Close())
	s = nil

	l := rehearse(t, dir)
	if compare {
		return
	}
	if os.Getenv("AFTERLINK_BACKUP_FIXTURE") == "" {
		t.Run("сверка с исходной копией", func(t *testing.T) { testChangedRows(t, dir) })
	}
	var after bytes.Buffer
	if n, err := l.ExportArticles(ctx, &after); err != nil || n != 501 || !bytes.Equal(before.Bytes(), after.Bytes()) {
		t.Fatal("экспорт после переноса", n, err)
	}
	catalog, err := l.Library(ctx)
	rehearsalCheck(t, err)
	if len(catalog.Articles) != 501 || catalog.Articles[500].ID != id || catalog.Articles[500].Seq != 1 {
		t.Fatal("потеряны статьи или порядок добавления")
	}
	for i, a := range added {
		if row := catalog.Articles[499-i]; row.ID != a.ID || row.Seq != int64(i+2) {
			t.Fatalf("другой ID или seq для позиции %d", i+2)
		}
	}
	checkRehearsalInbox(t, l, id)
	card, err := l.Card(ctx, id)
	rehearsalCheck(t, err)
	if !card.ManualPair || card.Origin != "inbox" || card.Status != "saved" || card.Current.ID != manual.Current.ID || card.Meta.Author != manual.Meta.Author ||
		len(card.Subscriptions) != 1 || card.Subscriptions[0].ID != 1 || len(card.History) != len(manual.History) {
		t.Fatal("потеряна текущая версия, история или привязка к подписке")
	}
	for i, old := range manual.History {
		v := card.History[i]
		if v.ID != old.ID || v.CreatedAt != old.CreatedAt || !reflect.DeepEqual(v.Meta, old.Meta) || v.HTML != old.HTML || v.MD != old.MD {
			t.Fatalf("изменён снимок №%d", old.ID)
		}
		for _, a := range []store.Artifact{old.HTML, old.MD} {
			if a.ID == 0 {
				continue
			}
			want, err := archive.ReadVerified(ctx, dir, a)
			rehearsalCheck(t, err)
			if got, err := l.ReadSnapshot(ctx, id, v.ID, a.Kind); err != nil || !bytes.Equal(got, want) {
				t.Fatal("изменены байты", a.Kind, a.ID, err)
			}
		}
	}
	// Повторная доставка того же события после сбоя подтверждения.
	conn, _ := targetPair(t)
	tag, err := conn.Exec(ctx, `UPDATE public.outbox SET delivered_at=NULL WHERE article_id=$1 AND delivered_at IS NOT NULL`, id)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatal("событие переноса", err)
	}
	if n, err := l.UpdateIndex(ctx); err != nil || n != 1 {
		t.Fatal("повтор события", n, err)
	}
	if old, err := l.Find(ctx, url.Values{"q": {"Прежний"}}); err != nil || len(old.Hits) != 0 || old.Report.Changed != 0 {
		t.Fatal("в выдаче старая редакция или индекс отстаёт", err)
	}
	r, err := l.Find(ctx, url.Values{"q": {`"Текущий контур"`}, "subscription_id": {"1"}, "author": {"Автор из ленты"}})
	if err != nil || len(r.Hits) != 1 || r.Hits[0].ID != id || r.Hits[0].SnapshotID != card.Current.ID || r.Skipped || r.Incomplete {
		t.Fatal("не найдена текущая редакция по подписке", err)
	}
	e, err := l.Fragment(ctx, id, card.Current.ID, r.Hits[0].BlockNo, search.MapVersion)
	if err != nil || !strings.Contains(e.Text, "Текущий контур") || e.Section != "Раздел" {
		t.Fatal("не подтверждена цитата", err)
	}
	if c, err := l.Card(ctx, added[1].ID); err != nil || c.Latest.ID != failed || c.Latest.State != "failed" || c.Latest.Attempts != 1 || c.RetryID != failed {
		t.Fatal("потерян отказ HTTP 404", err)
	}
	if c, err := l.Card(ctx, added[2].ID); err != nil || c.Latest.ID != delayed || c.Latest.State != "retry_wait" || c.Latest.NextAt != next || c.Latest.Attempts != 1 {
		t.Fatal("потеряна отсрочка HTTP 503", err)
	}
	if c, err := l.Card(ctx, j.ArticleID); err != nil || c.Status != "html" || c.Current.ID != j.SnapshotID || c.Current.HTML.ID != j.HTMLID || c.Latest.ID != j.ID || c.Latest.State != "queued" || !c.Busy {
		t.Fatal("потеряна контрольная точка или осталась аренда", err)
	}
	if data, err := l.ReadSnapshot(ctx, j.ArticleID, j.SnapshotID, "html"); err != nil || !bytes.Equal(data, raw) {
		t.Fatal("изменён HTML контрольной точки", err)
	}
	if data, mime, err := l.ReadImage(ctx, j.ArticleID, j.SnapshotID, hash); err != nil || mime != "image/png" || !bytes.Equal(data, pngData.Bytes()) {
		t.Fatal("изменена иллюстрация", err)
	}
	p, err := l.Processing(ctx, 1, ms)
	rehearsalCheck(t, err)
	if p.Counts["succeeded"] != 2 || p.Counts["queued"] != 2 || p.Counts["failed"] != 1 || p.Counts["retry_wait"] != 1 || len(p.History) != 6 {
		t.Fatal("изменился состав очереди", p.Counts)
	}
	history := make(map[int64]store.BatchJob)
	for _, batch := range p.History {
		for _, got := range batch.Jobs {
			history[got.ID] = got
		}
	}
	for _, b := range sourceJobs.History {
		for _, want := range b.Jobs {
			c, err := l.Card(ctx, want.ArticleID)
			rehearsalCheck(t, err)
			if j := c.Latest; j.ID == want.ID && (j.UpdatedAt != want.UpdatedAt || j.Stage != want.Stage || j.Error != want.Error || j.Warning != want.Warning || j.Operation != want.Operation) {
				t.Errorf("карточка задания №%d: этап %q, причина %q, время %d вместо %q, %q, %d", j.ID, j.Stage, j.Error, j.UpdatedAt, want.Stage, want.Error, want.UpdatedAt)
			}
			if want.ID == failed && (!c.Latest.SourceFailure || c.RetryError != want.Error || c.Error != want.Error) {
				t.Error("не совпадают причина отказа и подсказка повтора")
			}
			got := history[want.ID]
			if got.ArticleID != want.ArticleID || got.Stage != want.Stage || got.Error != want.Error || got.Warning != want.Warning || got.UpdatedAt != want.UpdatedAt || got.Operation != want.Operation {
				t.Errorf("изменилась история задания №%d", want.ID)
			}
		}
	}
	for _, path := range []string{"/processing", "/articles/" + string(added[2].ID)} {
		page := migratedPage(t, l, path)
		if !strings.Contains(page, "HTTP 503") || !strings.Contains(page, "Загрузка HTML") {
			t.Error("не показаны этап и причина отсрочки", path)
		}
	}
	retained := false
	stats, err := l.WalkArchive(ctx, func(a store.Artifact, data []byte) error {
		if a.Key == previous.Key && archive.Matches(previous, data) {
			retained = true
		}
		return nil
	})
	if err != nil || stats.Objects != 7 || stats.Unreferenced != 0 || !retained {
		t.Fatal("потеряна заменённая иллюстрация", stats, err)
	}
	if p.Schedule == nil || p.Schedule.Boundary != 1 || p.Schedule.Cursor != 2 || p.Schedule.NextAt != ms+60000 || p.Heartbeat != nil ||
		len(p.Runs) != 1 || p.Runs[0].Batch == nil || p.Runs[0].Batch.ID != j.BatchID || p.Runs[0].Reason != "scheduled" || p.Runs[0].FirstSeq != 2 || p.Runs[0].LastSeq != 2 {
		t.Fatal("не совпадают расписание, партия и история запуска")
	}
	if os.Getenv("AFTERLINK_BACKUP_FIXTURE") == "1" {
		// Пересборка из копии не должна подтвердить отложенное событие вместо прежнего владельца.
		_, err := conn.Exec(ctx, `UPDATE public.outbox SET delivered_at=NULL,attempts=4,token='old',lease_until='2040-01-02 UTC',next_at='2040-01-01 UTC'`)
		rehearsalCheck(t, err)
		return
	}
	// Сначала продолжается контрольная точка с локальной иллюстрацией.
	if ok, err := worker.WorkOnce(ctx, l, &httpclient.Client{Now: clock, Policy: httpclient.DefaultPolicy(), Transport: noPublisher{t}}); err != nil || !ok {
		t.Fatal("продолжение контрольной точки", err)
	}
	if c, err := l.Card(ctx, j.ArticleID); err != nil || c.Current.HTML.ID != j.HTMLID || c.Status != "saved" {
		t.Fatal("публикация контрольной точки", err)
	}
	if ok, err := worker.WorkOnce(ctx, l, &httpclient.Client{Now: clock, Policy: httpclient.DefaultPolicy(), Transport: recoveredSite{t, 900001}}); err != nil || !ok {
		t.Fatal("продолжение обновления", err)
	}
	if c, err := l.Card(ctx, id); err != nil || c.Latest.ID != refresh || c.Latest.State != "succeeded" || c.Current.HTML.ID <= img.ID || c.ManualPair {
		t.Fatal("новая версия после переноса", err)
	}
	ms += 60000
	failureID := added[1].ID
	if c, err := l.Card(ctx, failureID); err != nil || c.UnavailableSince == nil || c.CheckError != "HTTP 404" {
		t.Fatal("утрачена проверка 404", err)
	}
	job, err := l.StartDownload(ctx, failureID, 0)
	rehearsalCheck(t, err)
	client := &httpclient.Client{Now: clock, Policy: httpclient.DefaultPolicy(), Transport: missingSite{t, 400}}
	if _, err := worker.Download(ctx, l, job, client); err == nil {
		t.Fatal("ожидался отказ сайта")
	}
	if c, err := l.Card(ctx, failureID); err != nil || c.Error == "HTTP 404" || c.CheckError != "HTTP 400" || c.UnavailableSince == nil || strings.Contains(migratedPage(t, l, "/articles/"+string(failureID)), "HTTP 404") {
		t.Error("вместо новой ошибки показан прежний отказ", err)
	}
	ms += 60000
	job, err = l.StartDownload(ctx, failureID, 0)
	rehearsalCheck(t, err)
	client.Transport = recoveredSite{t, 910001}
	version, err := worker.Download(ctx, l, job, client)
	rehearsalCheck(t, err)
	if c, err := l.Card(ctx, failureID); err != nil || c.UnavailableSince != nil || c.CheckError != "" || c.Error != "" || c.Status != "saved" {
		t.Fatal("после успешной загрузки осталась ошибка сайта", err)
	}
	ms = next
	client.Transport = recoveredSite{t, 910002}
	if ok, err := worker.WorkOnce(ctx, l, client); err != nil || !ok {
		t.Fatal("продолжение после 503", err)
	}
	if c, err := l.Card(ctx, added[2].ID); err != nil || c.Latest.ID != delayed || c.Latest.State != "succeeded" || c.Latest.Stage == "download" || c.Latest.Error != "" || c.CheckError != "" || c.Latest.UpdatedAt == delayedAt {
		t.Fatal("устаревшая отсрочка после успешного повтора", err)
	}
	if strings.Contains(migratedPage(t, l, "/processing"), "HTTP 503") {
		t.Fatal("старая ошибка в истории завершённого задания")
	}
	ms += 60000
	check, err := l.StartDownload(ctx, failureID, version)
	rehearsalCheck(t, err)
	client.Transport = missingSite{t, 404}
	if _, err := worker.Download(ctx, l, check, client); err == nil {
		t.Fatal("ожидался отказ сайта")
	}
	if c, err := l.Card(ctx, failureID); err != nil || c.UnavailableSince == nil || c.CheckedAt == nil || *c.UnavailableSince != *c.CheckedAt || c.CheckError != "HTTP 404" || c.Status != "saved" || c.Current.MD.ID == 0 {
		t.Fatal("после 404 осталась успешная проверка или пропала копия", err)
	}
}

func TestBackupDelays(t *testing.T) {
	c, _ := targetPair(t)
	var ok bool
	err := c.QueryRow(t.Context(), `SELECT (SELECT count(*)=1 FROM public.outbox WHERE delivered_at IS NULL AND token IS NULL AND lease_until IS NULL AND attempts=4 AND next_at='2040-01-01 UTC') AND (SELECT count(*)=1 FROM public.search_documents) AND NOT EXISTS(SELECT FROM public.jobs WHERE token IS NOT NULL)`).Scan(&ok)
	if err != nil || !ok {
		t.Fatal("потеряны попытки или отсрочка, осталась аренда или не восстановлен поиск", err)
	}
}

type missingSite struct {
	t      *testing.T
	status int
}

func (s missingSite) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.String() != rehearsalAddress(s.t, 910001).URL {
		s.t.Fatal("посторонний запрос")
	}
	return &http.Response{StatusCode: s.status, Header: http.Header{}, Body: http.NoBody}, nil
}

type recoveredSite struct {
	t      *testing.T
	number int
}

func (s recoveredSite) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.String() != rehearsalAddress(s.t, s.number).URL {
		s.t.Fatal("посторонний запрос")
	}
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/html"}}, Body: io.NopCloser(strings.NewReader(fmt.Sprintf(`<article data-article-id="%d"><h1>Снова доступна</h1><div id="post-content-body"><p>Успешное обновление</p></div></article>`, s.number)))}, nil
}
