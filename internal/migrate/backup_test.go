//go:build slice

package migrate

import (
	"bytes"
	"errors"
	"image"
	"image/png"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jtprogru/afterlink/internal/article"
	"github.com/jtprogru/afterlink/internal/httpclient"
	"github.com/jtprogru/afterlink/internal/postgres"
	"github.com/jtprogru/afterlink/internal/search"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
	"github.com/jtprogru/afterlink/internal/worker"
)

func TestBackupLarge(t *testing.T) {
	ctx := t.Context()
	c, b := targetPair(t)
	l, err := postgres.Open(ctx, c, b)
	rehearsalCheck(t, err)
	a := rehearsalAddress(t, 910010)
	raw := `<article data-article-id="910010"><h1>Предел</h1><div id="post-content-body">` + strings.Repeat("<p>"+strings.Repeat("a ", 100000)+"</p>", 11) + `<p>Конец проекции</p></div></article>`
	_, err = l.SaveBrowserHTML(ctx, a.ArticleID(), 0, []byte(raw))
	rehearsalCheck(t, err)
	// При первом восстановлении отклоняем не первую, а одну из последних порций.
	_, err = c.Exec(ctx, `ALTER TABLE public.search_parts ADD CONSTRAINT force_large_failure CHECK(block_no<>11 OR part_no<450)`)
	rehearsalCheck(t, err)
}

func TestBackupReadable(t *testing.T) {
	ctx := t.Context()
	c, b := targetPair(t)
	l, err := postgres.Open(ctx, c, b)
	rehearsalCheck(t, err)
	card, err := l.Card(ctx, rehearsalAddress(t, 910010).ArticleID())
	rehearsalCheck(t, err)
	if md, err := l.ReadSnapshot(ctx, card.ID, card.Current.ID, "md"); err != nil || bytes.Count(md, []byte("a ")) < 1000000 {
		t.Fatal("большой Markdown недоступен", err)
	}
	if status, err := l.IndexStatus(ctx); err != nil || !strings.Contains(status, "markdown=3 indexed=2 lag=1 ") {
		t.Fatal("неверное отставание", status, err)
	}
	if hit, ok, err := l.FindFirst(ctx, "Текущий контур"); err != nil || !ok || hit.ID != rehearsalAddress(t, 900001).ArticleID() {
		t.Fatal("потерян исправный документ", err)
	}
	var partial bool
	rehearsalCheck(t, c.QueryRow(ctx, `SELECT EXISTS(SELECT FROM public.search_parts WHERE article_id=$1)`, card.ID).Scan(&partial))
	if partial {
		t.Fatal("остались части неудавшейся публикации")
	}
	_, err = c.Exec(ctx, `ALTER TABLE public.search_parts DROP CONSTRAINT force_large_failure`)
	rehearsalCheck(t, err)
}

func TestBackupLargeSearch(t *testing.T) {
	ctx := t.Context()
	c, b := targetPair(t)
	l, err := postgres.Open(ctx, c, b)
	rehearsalCheck(t, err)
	if status, err := l.IndexStatus(ctx); err != nil || !strings.Contains(status, "markdown=3 indexed=3 lag=0 ") {
		t.Fatal("не восстановлен индекс", status, err)
	}
	r, err := l.Find(ctx, url.Values{"q": {`Предел "Конец проекции"`}})
	if err != nil || r.Incomplete || r.Skipped || len(r.Hits) != 1 || r.Hits[0].ID != rehearsalAddress(t, 910010).ArticleID() || r.Hits[0].BlockNo != 12 || len(r.Hits[0].Excerpt) == 0 {
		t.Fatal("не найден конец большого документа", err)
	}
}

// Свежая пара после восстановления копии TestMigrationRehearsal и пересборки поиска.
func TestMigratedRestore(t *testing.T) {
	ctx := t.Context()
	conn, bucket := targetPair(t)
	l, err := postgres.Open(ctx, conn, bucket)
	rehearsalCheck(t, err)
	manual := rehearsalAddress(t, 900001)
	id := manual.ArticleID()
	catalog, err := l.Library(ctx)
	rehearsalCheck(t, err)
	if len(catalog.Articles) != 501 || catalog.Articles[500].ID != id || catalog.Articles[500].Seq != 1 {
		t.Fatal("изменился состав библиотеки или первая статья")
	}
	var want, got strings.Builder
	want.WriteString(manual.URL + "\n")
	for i := range 500 {
		a := rehearsalAddress(t, 910000+i)
		if row := catalog.Articles[499-i]; row.ID != a.ArticleID() || row.Seq != int64(i+2) {
			t.Fatalf("другой ID или seq для позиции %d", i+2)
		}
		want.WriteString(a.URL + "\n")
	}
	if n, err := l.ExportArticles(ctx, &got); err != nil || n != 501 || got.String() != want.String() {
		t.Fatal("экспорт восстановленной библиотеки", n, err)
	}
	checkRehearsalInbox(t, l, id)

	const first = rehearsalStart + 601000
	const scheduled = first + 2 + 60000
	card, err := l.Card(ctx, id)
	rehearsalCheck(t, err)
	if !card.ManualPair || card.Origin != "inbox" || card.Status != "saved" || card.Current.ID != 3 || len(card.History) != 3 ||
		card.Meta.Author != "Автор из ленты" || len(card.Subscriptions) != 1 || card.Subscriptions[0].ID != 1 ||
		!card.Busy || card.Latest.ID != 6 || card.Latest.Operation != "refresh" || card.Latest.State != "queued" {
		t.Fatal("потеряны ручная копия, происхождение или ожидающее обновление")
	}
	checkBytes := func(v store.Snapshot, kind string, want []byte) {
		t.Helper()
		if data, err := l.ReadSnapshot(ctx, v.ArticleID, v.ID, kind); err != nil || !bytes.Equal(data, want) {
			t.Fatalf("изменены байты %s снимка №%d: %v", kind, v.ID, err)
		}
	}
	for i, edition := range []struct {
		id, html, md, created int64
		phrase                string
	}{
		{3, 3, 4, first + 1, "Текущий контур"},
		{2, 1, 2, first, "Прежний контур"},
		{1, 1, 0, first, "Прежний контур"},
	} {
		v := card.History[i]
		if v.ID != edition.id || v.HTML.ID != edition.html || v.MD.ID != edition.md ||
			v.HTML.HTMLOrigin != "manual" || v.CreatedAt != edition.created || v.Meta.Author != "" {
			t.Fatalf("изменена ручная редакция на позиции %d", i+1)
		}
		raw := []byte(`<article data-article-id="900001"><h1>Проверка переноса</h1><div id="post-content-body"><h2>Раздел</h2><p>` + edition.phrase + `</p></div></article>`)
		checkBytes(v, "html", raw)
		if v.MD.ID != 0 {
			doc, err := source.Extract(ctx, manual, raw)
			rehearsalCheck(t, err)
			md, err := article.MarkdownDocument(ctx, doc.Body, doc.Meta.Title, manual.URL, doc.Meta.Complexity, doc.Meta.Labels)
			rehearsalCheck(t, err)
			checkBytes(v, "md", md)
		}
	}
	if old, err := l.Find(ctx, url.Values{"q": {`"Прежний контур"`}}); err != nil || len(old.Hits) != 0 || old.Report.Changed != 0 {
		t.Fatal("в поиске старая редакция или индекс отстаёт", err)
	}
	r, err := l.Find(ctx, url.Values{"q": {`"Текущий контур"`}, "subscription_id": {"1"}, "author": {"Автор из ленты"}})
	if err != nil || len(r.Hits) != 1 || r.Hits[0].ID != id || r.Hits[0].SnapshotID != card.Current.ID || r.Skipped || r.Incomplete {
		t.Fatal("не найдена текущая редакция по подписке", err)
	}
	block := r.Hits[0].BlockNo
	if _, err := l.Fragment(ctx, id, card.History[1].ID, block, search.MapVersion); !errors.Is(err, search.ErrChanged) {
		t.Fatal("прежняя цитата не отмечена устаревшей", err)
	}
	if e, err := l.Fragment(ctx, id, card.Current.ID, block, search.MapVersion); err != nil || e.Section != "Раздел" || !strings.Contains(e.Text, "Текущий контур") {
		t.Fatal("не подтверждена текущая цитата", err)
	}

	checkpoint := rehearsalAddress(t, 910000).ArticleID()
	before, err := l.Card(ctx, checkpoint)
	rehearsalCheck(t, err)
	if before.Status != "html" || len(before.History) != 1 || before.Current.ID != 4 || before.Current.HTML.ID != 5 || before.Current.CreatedAt != scheduled ||
		!before.Busy || before.Latest.ID != 5 || before.Latest.State != "queued" || before.Latest.Attempts != 1 {
		t.Fatal("потеряна контрольная точка или задание уже выполнялось")
	}
	const imageURL = "https://habrastorage.org/files/910000.png"
	checkBytes(before.Current, "html", []byte(`<article data-article-id="910000"><h1>Из выпуска</h1><div id="post-content-body"><p>Иллюстрация</p><img src="`+imageURL+`"></div></article>`))
	gray := func(size int) []byte {
		t.Helper()
		var buf bytes.Buffer
		rehearsalCheck(t, png.Encode(&buf, image.NewGray(image.Rect(0, 0, size, size))))
		return buf.Bytes()
	}
	previous, current := gray(1), gray(2)
	checkImage := func(version int64) {
		t.Helper()
		data, mime, err := l.ReadImage(ctx, checkpoint, version, article.ImageHash(imageURL))
		if err != nil || mime != "image/png" || !bytes.Equal(data, current) {
			t.Fatal("изменена иллюстрация снимка", version, err)
		}
	}
	checkImage(before.Current.ID)
	retained := false
	stats, err := l.WalkArchive(ctx, func(a store.Artifact, data []byte) error {
		if a.ArticleID == checkpoint && a.Kind == "img" && bytes.Equal(data, previous) {
			retained = true
		}
		return nil
	})
	if err != nil || stats.Objects != 7 || stats.Unreferenced != 0 || stats.NotUploaded != 0 || !retained {
		t.Fatal("состав архива или заменённая иллюстрация", stats, err)
	}

	if c, err := l.Card(ctx, rehearsalAddress(t, 910001).ArticleID()); err != nil || c.CheckError != "HTTP 404" || c.UnavailableSince == nil ||
		c.Latest.ID != 3 || c.Latest.Error != "HTTP 404" || !c.Latest.SourceFailure || c.Latest.State != "failed" || c.Latest.Attempts != 1 || c.RetryID != 3 {
		t.Fatal("потерян отказ HTTP 404", err)
	}
	if c, err := l.Card(ctx, rehearsalAddress(t, 910002).ArticleID()); err != nil || c.CheckError != "HTTP 503" ||
		c.Latest.ID != 4 || c.Latest.Error != "HTTP 503" || c.Latest.Stage != "download" || c.Latest.UpdatedAt != first+1002 || c.Latest.State != "retry_wait" || c.Latest.Attempts != 1 || c.Latest.NextAt != first+2+3600000 {
		t.Fatal("потеряна отсрочка HTTP 503", err)
	}
	p, err := l.Processing(ctx, 1, scheduled)
	rehearsalCheck(t, err)
	if len(p.History) != 6 || p.Heartbeat != nil || p.Counts["succeeded"] != 2 || p.Counts["queued"] != 2 || p.Counts["failed"] != 1 || p.Counts["retry_wait"] != 1 {
		t.Fatal("изменился состав очереди", p.Counts)
	}
	plan := store.Schedule{ID: 1, Period: 1, Cap: 1, Zone: "UTC", Boundary: 1, Cursor: 2, NextAt: scheduled + 60000}
	if p.Schedule == nil || *p.Schedule != plan || len(p.Runs) != 1 || p.Runs[0].Batch == nil || p.Runs[0].Batch.ID != before.Latest.BatchID ||
		p.Runs[0].Reason != "scheduled" || p.Runs[0].ScheduledAt != scheduled || p.Runs[0].RunAt != scheduled || p.Runs[0].FirstSeq != 2 || p.Runs[0].LastSeq != 2 {
		t.Fatal("изменились расписание, партия или история запуска")
	}
	checkState := func(snapshots, artifacts, unfinished, pending int) {
		t.Helper()
		var ok bool
		rehearsalCheck(t, conn.QueryRow(ctx, `SELECT
			(SELECT count(*)=$1 FROM public.snapshots) AND (SELECT count(*)=$2 FROM public.artifacts)
			AND (SELECT count(*)=6 AND count(*) FILTER (WHERE finished_at IS NULL)=$3 AND count(token)=0 FROM public.jobs)
			AND (SELECT count(*) FILTER (WHERE delivered_at IS NULL)=$4 AND count(token)=0 FROM public.outbox)
			AND (SELECT count(*)=21 FROM public.discoveries)`, snapshots, artifacts, unfinished, pending).Scan(&ok))
		if !ok {
			t.Fatal("лишние или потерянные записи либо остались аренды")
		}
	}
	checkState(4, 7, 3, 1)

	job, ok, err := l.ClaimWork(ctx, scheduled)
	if err != nil || !ok || job.Attempts != 1 {
		t.Fatal("не выдана контрольная точка", err)
	}
	client := &httpclient.Client{Now: func() time.Time { return time.UnixMilli(scheduled) }, Policy: httpclient.DefaultPolicy(), Transport: noPublisher{t}}
	version, err := worker.Download(ctx, l, job.Publication, client)
	rehearsalCheck(t, err)
	if again, err := l.Publish(ctx, job.Publication); err != nil || again != version {
		t.Fatal("повтор публикации вернул другой снимок", again, err)
	}
	after, err := l.Card(ctx, checkpoint)
	rehearsalCheck(t, err)
	if after.Busy || after.Latest.ID != before.Latest.ID || after.Latest.State != "succeeded" || after.Latest.Attempts != 1 || after.Status != "saved" ||
		len(after.History) != 2 || after.History[1].ID != before.Current.ID || after.Current.HTML != before.Current.HTML ||
		after.Current.ID != version || version <= 4 || after.Current.MD.ID <= 7 {
		t.Fatal("дубль задания, потеря HTML или неверные ID после публикации")
	}
	checkImage(version)
	checkState(5, 8, 2, 2)
	if stats, err := l.WalkArchive(ctx, nil); err != nil || stats.Objects != 8 || stats.Unreferenced != 0 || stats.NotUploaded != 0 {
		t.Fatal("после продолжения должен добавиться только Markdown", stats, err)
	}
}
