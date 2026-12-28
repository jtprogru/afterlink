//go:build slice

package postgres

import (
	"context"
	"errors"
	"io"
	"os"
	"testing"

	"github.com/jtprogru/afterlink/internal/article"
	"github.com/jtprogru/afterlink/internal/feeds"
	"github.com/jtprogru/afterlink/internal/rustfs"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

func deletionClient(t *testing.T) *rustfs.Client {
	t.Helper()
	client, err := rustfs.New(os.Getenv("AWS_ENDPOINT_URL_S3"), "afterlink-slice", os.Getenv("AFTERLINK_DELETE_ID"), os.Getenv("AFTERLINK_DELETE_SECRET"))
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func TestMissingWebFixture(t *testing.T) {
	ctx := t.Context()
	l, err := Open(ctx, connectSlice(t, ctx), sliceBucket(t, "afterlink-slice"))
	if err != nil {
		t.Fatal(err)
	}
	id := queueArticle(t, ctx, l, "99601").ArticleID()
	j, err := l.StartDownload(ctx, id, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err = l.FailDownload(ctx, j, "unavailable", &store.PageCheck{Message: "HTTP 451", Unavailable: true}); err != nil {
		t.Fatal(err)
	}
	if c, err := l.Card(ctx, id); err != nil || !c.MissingCopy {
		t.Fatal("нет отказа 451", err)
	}
}

type lostDelete struct{ *rustfs.Client }

func (b lostDelete) DeleteArticleObject(ctx context.Context, id source.ArticleID, key string) error {
	if err := b.Client.DeleteArticleObject(ctx, id, key); err != nil {
		return err
	}
	return io.ErrUnexpectedEOF
}

// Запуск на восстановленной копии, с действующим расписанием и чужими заданиями.
func TestDeleteArticle(t *testing.T) {
	ctx := t.Context()
	conn, bucket := connectSlice(t, ctx), sliceBucket(t, "afterlink-slice")
	l, err := Open(ctx, conn, bucket)
	if err != nil || l.DeletionEnabled() {
		t.Fatal("после восстановления нет отдельного разрешения", err)
	}
	deleter := deletionClient(t)
	if count, e := l.EnableDeletion(ctx, deleter); e != nil || count != 0 || !l.DeletionEnabled() {
		t.Fatal("не включено удаление", count, e)
	}
	before, err := l.WalkArchive(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	a := queueArticle(t, ctx, l, "99602")
	id := a.ArticleID()
	identity := store.ArticleIdentity(a)
	digest := feeds.Digest(identity)
	_, err = conn.Exec(ctx, `WITH d AS (INSERT INTO public.discoveries(identity,identity_digest,url,first_seen_at,last_seen_at,decision,article_id) VALUES ($1,$2,$3,1,1,'saved',$4) RETURNING discovery_id)
	 INSERT INTO public.discovery_origins(discovery_id,subscription_id,feed_id,first_seen_at,last_seen_at)
	 SELECT discovery_id,subscription_id,feed_id,1,1 FROM d CROSS JOIN public.subscriptions LIMIT 1`, identity, digest, a.URL, id)
	if err != nil {
		t.Fatal(err)
	}
	raw := []byte(`<article data-article-id="99602"><h1>Удаляемая статья</h1><div id="post-content-body"><p>Проверка</p><img src="https://habrastorage.org/example.png"></div></article>`)
	j, err := l.PrepareManual(ctx, id, 0, raw)
	if err != nil {
		t.Fatal(err)
	}
	if err = l.SaveImage(ctx, j, article.ImageHash("https://habrastorage.org/example.png"), chart(t, 200), "image/png"); err != nil {
		t.Fatal(err)
	}
	card := func() store.ArticleCard {
		t.Helper()
		c, e := l.Card(ctx, id)
		if e != nil {
			t.Fatal(e)
		}
		return c
	}
	remove := func(c store.ArticleCard) error { return l.DeleteArticle(ctx, id, c.Seq, c.Current.ID, c.Latest.ID) }
	if err = remove(card()); !errors.Is(err, store.ErrConflict) {
		t.Fatal("удаление во время PUT", err)
	}
	first, err := l.Publish(ctx, j)
	if err != nil {
		t.Fatal(err)
	}
	old := card()
	if _, err = l.SaveBrowserHTML(ctx, id, first, raw); err != nil {
		t.Fatal(err)
	}
	if err = remove(old); !errors.Is(err, store.ErrConflict) {
		t.Fatal("устаревшая карточка", err)
	}
	if _, err = l.UpdateIndex(ctx); err != nil {
		t.Fatal(err)
	}
	c := card()
	if len(c.History) != 2 {
		t.Fatal("нет двух версий")
	}
	if err = bucket.DeleteArticleObject(ctx, id, c.Current.HTML.Key); !errors.Is(err, rustfs.ErrDenied) {
		t.Fatal("основной клиент не должен удалять", err)
	}
	if err = deleter.PutIfAbsent(ctx, c.Current.HTML.Key, raw); !errors.Is(err, rustfs.ErrDenied) {
		t.Fatal("клиент удаления не должен писать", err)
	}
	other := connectSlice(t, ctx)
	if _, err = other.Exec(ctx, `SELECT pg_advisory_lock_shared(hashtextextended($1,1))`, id); err != nil {
		t.Fatal(err)
	}
	if err = remove(c); !errors.Is(err, store.ErrConflict) {
		t.Fatal("не дождались окончания PUT", err)
	}
	if err = other.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err = conn.Exec(ctx, `UPDATE public.discoveries SET url='https://habr.com/ru/articles/42/' WHERE article_id=$1`, id); err != nil {
		t.Fatal(err)
	}
	if err = remove(c); !errors.Is(err, store.ErrConflict) {
		t.Fatal("удалена чужая находка", err)
	}
	if _, err = conn.Exec(ctx, `UPDATE public.discoveries SET url=$2 WHERE article_id=$1`, id, a.URL); err != nil {
		t.Fatal(err)
	}
	if _, err = conn.Exec(ctx, `INSERT INTO public.article_cleanup(seq,article_id,object_keys) VALUES($1,$2,ARRAY[$3::text])`, c.Seq, id, c.Current.HTML.Key); err != nil {
		t.Fatal(err)
	}
	if _, err = l.ResumeDeletion(ctx); !errors.Is(err, store.ErrCleanupPending) {
		t.Fatal("принят журнал с действующим ключом", err)
	}
	if _, err = conn.Exec(ctx, `DELETE FROM public.article_cleanup WHERE seq=$1`, c.Seq); err != nil {
		t.Fatal(err)
	}
	if _, err = conn.Exec(ctx, `CREATE FUNCTION pg_temp.block_delete() RETURNS trigger LANGUAGE plpgsql AS $$BEGIN RAISE EXCEPTION 'rollback'; END$$;
	CREATE TRIGGER stop_delete BEFORE DELETE ON public.articles FOR EACH ROW EXECUTE FUNCTION pg_temp.block_delete()`); err != nil {
		t.Fatal(err)
	}
	if err = remove(c); err == nil {
		t.Fatal("нет отката")
	}
	if _, err = conn.Exec(ctx, `DROP TRIGGER stop_delete ON public.articles`); err != nil {
		t.Fatal(err)
	}
	if stats, err := l.WalkArchive(ctx, nil); err != nil || stats.Objects != before.Objects+5 {
		t.Fatal("утрата до commit", stats, err)
	}
	l.deleter = lostDelete{deleter}
	if err = remove(c); !errors.Is(err, store.ErrCleanupPending) {
		t.Fatal("потерянный ответ DELETE", err)
	}
	if _, err = l.Card(ctx, id); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("статья осталась", err)
	}
	if _, err = l.WalkArchive(ctx, nil); !errors.Is(err, store.ErrCleanupPending) {
		t.Fatal("неполный архив принят", err)
	}
	if _, err = l.AddArticles(ctx, []source.Address{a}, fixtureTime); !errors.Is(err, store.ErrConflict) {
		t.Fatal("повторное добавление до очистки", err)
	}
	l, err = Open(ctx, conn, bucket)
	if err != nil {
		t.Fatal(err)
	}
	if count, e := l.EnableDeletion(ctx, deleter); e != nil || count != 1 {
		t.Fatal("не подтверждено возобновление одной очистки", count, e)
	}
	if stats, err := l.WalkArchive(ctx, nil); err != nil || stats != before {
		t.Fatal("архив после повтора", stats, before, err)
	}
	var left bool
	err = conn.QueryRow(ctx, `SELECT EXISTS(SELECT FROM public.discoveries WHERE identity_digest=$2 UNION ALL SELECT FROM public.search_parts WHERE article_id=$1 UNION ALL SELECT FROM public.article_cleanup WHERE article_id=$1)`, id, digest).Scan(&left)
	if err != nil || left {
		t.Fatal("остались данные", err)
	}
	if n, err := l.Boundary(ctx); err != nil || n != c.Seq {
		t.Fatal("граница после удаления", n, err)
	}
	queueArticle(t, ctx, l, "99602")
	fresh := card()
	if fresh.Seq <= c.Seq || fresh.Current.ID != 0 || fresh.Latest.ID != 0 {
		t.Fatal("повторное добавление")
	}
	if err = l.DeleteArticle(ctx, id, c.Seq, 0, 0); !errors.Is(err, store.ErrConflict) {
		t.Fatal("удалена заново добавленная статья", err)
	}
	preview, err := l.PreviewBatch(ctx, 0)
	if err != nil || preview.Count == 0 || preview.Waiting[len(preview.Waiting)-1].ArticleID != id {
		t.Fatal("нет ссылки в расчёте", err)
	}
	if err = remove(fresh); err != nil {
		t.Fatal(err)
	}
	queueArticle(t, ctx, l, "99602")
	if _, err = l.StartBatch(ctx, preview.Count, preview.Fingerprint, fixtureTime); !errors.Is(err, store.ErrConflict) {
		t.Fatal("принят старый расчёт партии", err)
	}
	broken := *l
	broken.objects = failedImagePut{l.objects}
	job, err := broken.PrepareManual(ctx, id, 0, raw)
	if !errors.Is(err, io.ErrClosedPipe) {
		t.Fatal("нет прерванного PUT", err)
	}
	var lateKey string
	if err = conn.QueryRow(ctx, `UPDATE public.jobs SET token=NULL,lease_until=NULL,failure='convert',finished_at=clock_timestamp() WHERE operation_id=$1 RETURNING html_key`, job.Operation).Scan(&lateKey); err != nil {
		t.Fatal(err)
	}
	if err = remove(card()); err != nil {
		t.Fatal(err)
	}
	if err = bucket.PutIfAbsent(ctx, lateKey, raw); err != nil {
		t.Fatal(err)
	}
	if _, err = l.ResumeDeletion(ctx); err != nil {
		t.Fatal(err)
	}
	if stats, err := l.WalkArchive(ctx, nil); err != nil || stats != before {
		t.Fatal("поздний PUT не удалён", stats, err)
	}
	queueArticle(t, ctx, l, "99602")
	job, err = broken.PrepareManual(ctx, id, 0, raw)
	if !errors.Is(err, io.ErrClosedPipe) {
		t.Fatal(err)
	}
	if err = l.RetryManual(ctx, job, raw); err != nil {
		t.Fatal(err)
	}
	if _, err = l.Publish(ctx, job); err != nil {
		t.Fatal(err)
	}
	published := card()
	if err = remove(published); err != nil {
		t.Fatal(err)
	}
	if err = bucket.PutIfAbsent(ctx, published.Current.HTML.Key, raw); err != nil {
		t.Fatal(err)
	}
	if _, err = l.ResumeDeletion(ctx); err != nil {
		t.Fatal(err)
	}
	if stats, err := l.WalkArchive(ctx, nil); err != nil || stats != before {
		t.Fatal("первый PUT пришёл после успешного повтора и удаления", stats, err)
	}
	testDeleteGeneric(t, l)
}

func testDeleteGeneric(t *testing.T, l *Library) {
	t.Helper()
	ctx := t.Context()
	s := &deletionSlice{T: t, ctx: ctx, Library: l}
	a, err := source.Resolve("https://notes.example/delete?x=1&x=2")
	s.must(err)
	id, identity := a.ArticleID(), store.ArticleIdentity(a)
	s.exec(`INSERT INTO discoveries(identity,identity_digest,url,first_seen_at,last_seen_at) VALUES ($1,$2,$3,1,1)`, identity, feeds.Digest(identity), a.URL)
	_, err = l.AddArticles(ctx, []source.Address{a}, fixtureTime)
	s.must(err)
	card, err := l.Card(ctx, id)
	s.must(err)
	s.exec(`UPDATE discoveries SET url=url||'#changed' WHERE article_id=$1`, id)
	if err := l.DeleteArticle(ctx, id, card.Seq, 0, 0); !errors.Is(err, store.ErrConflict) {
		t.Fatal("удалена находка с другим полным URL", err)
	}
	s.exec(`UPDATE discoveries SET url=$2 WHERE article_id=$1`, id, a.URL)
	s.must(l.DeleteArticle(ctx, id, card.Seq, 0, 0))
	s.check(`SELECT NOT EXISTS(SELECT FROM discoveries WHERE identity=$1)`, identity)
	added, err := l.AddArticles(ctx, []source.Address{a}, fixtureTime)
	if err != nil || !added[0].Inserted || added[0].ID != id {
		t.Fatal("повторное добавление", added, err)
	}
}
