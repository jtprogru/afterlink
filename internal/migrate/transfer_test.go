//go:build slice

package migrate

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jtprogru/afterlink/internal/archive"
	"github.com/jtprogru/afterlink/internal/feeds"
	"github.com/jtprogru/afterlink/internal/httpclient"
	"github.com/jtprogru/afterlink/internal/pgconfig"
	"github.com/jtprogru/afterlink/internal/postgres"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
	"github.com/jtprogru/afterlink/internal/web"
	"github.com/jtprogru/afterlink/internal/worker"
)

func targetPair(t *testing.T) (*pgx.Conn, postgres.Objects) {
	t.Helper()
	cfg, b, err := pgconfig.Config("afterlink", true)
	if err != nil {
		t.Fatal(err)
	}
	c, err := pgx.ConnectConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close(context.Background()) })
	return c, b
}

func rehearse(t *testing.T, dir string) *postgres.Library {
	t.Helper()
	c, b := targetPair(t)
	ctx := t.Context()
	read := func() []byte {
		data, err := os.ReadFile(filepath.Join(dir, "afterlink.sqlite3"))
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	before := read()
	run := func(code int, space string, args ...string) string {
		t.Helper()
		profile := `(version 1)(allow default)(deny file-write*)(deny network-outbound)(allow network-outbound (remote ip "localhost:*"))`
		argv := []string{"-p", profile, os.Getenv("AFTERLINK_MIGRATOR"), "--from-dir", dir}
		cmd := exec.CommandContext(ctx, "/usr/bin/sandbox-exec", append(argv, args...)...)
		cmd.Env = append(os.Environ(), "AFTERLINK_TARGET_BYTES="+space)
		out, err := cmd.CombinedOutput()
		if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != code || bytes.Contains(out, []byte(dir)) || bytes.Contains(out, []byte("https://")) {
			t.Fatalf("код переноса (ожидался %d): %v; %s", code, err, out)
		}
		if !bytes.Equal(before, read()) {
			t.Fatal("изменился источник")
		}
		return string(out)
	}
	space := os.Getenv("AFTERLINK_TARGET_BYTES")
	if diag := run(1, "1"); !strings.Contains(diag, "места") {
		t.Fatal(diag)
	}
	t.Log(strings.TrimSpace(run(0, space, "--dry-run")))
	if err := postgres.CheckUnused(ctx, c, b); err != nil {
		t.Fatal("проба изменила цель", err)
	}
	t.Log(strings.TrimSpace(run(0, space)))
	run(1, space)
	run(1, space, "--dry-run")
	l, err := postgres.Open(ctx, c, b)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func pendingBrowser(t *testing.T) (string, source.ArticleID) {
	t.Helper()
	ctx, dir := t.Context(), sourceDir(t)
	s, err := store.Open(ctx, dir, false)
	if err != nil {
		t.Fatal(err)
	}
	addr, _ := source.Resolve("https://habr.com/ru/articles/81777/")
	id, _, err := s.AddArticle(ctx, addr, 123)
	if err != nil {
		t.Fatal(err)
	}
	h, err := archive.Put(ctx, dir, id, "html", "manual", []byte(`<article data-article-id="81777"><h1>Перенос</h1><div id="post-content-body"><p>Проверка очереди</p><img src="https://habrastorage.org/a.png"></div></article>`))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.EnqueueBrowser(ctx, h, 124); err != nil {
		t.Fatal(err)
	}
	clock := func() time.Time { return time.UnixMilli(125) }
	j, err := s.Claim(ctx, clock)
	if err != nil || j.Token == "" {
		t.Fatal("не выдана аренда", err)
	}
	if err := s.Fail(ctx, j, "Не удалось извлечь текст", false, clock); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Enqueue(ctx, id, "retry", 0, j.ID, 125); err != nil {
		t.Fatal(err)
	}
	j, err = s.Claim(ctx, clock)
	if err != nil || j.Token == "" || j.HTMLID != 1 {
		t.Fatal("не выдана аренда повтора", err)
	}
	rehearsalCheck(t, s.ControlBatch(ctx, j.BatchID, "pause", 126))
	if err := s.Heartbeat(ctx, clock); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	return dir, id
}

type noPublisher struct{ t *testing.T }

func (n noPublisher) RoundTrip(*http.Request) (*http.Response, error) {
	n.t.Fatal("миграция обратилась к издателю")
	return nil, io.ErrUnexpectedEOF
}

func migratedPage(t *testing.T, l *postgres.Library, path string) string {
	t.Helper()
	const host = "127.0.0.1:31234"
	s, err := web.NewDirect(l, &httpclient.Client{Policy: httpclient.DefaultPolicy()}, host, false)
	rehearsalCheck(t, err)
	r := httptest.NewRequestWithContext(t.Context(), "GET", "http://"+host+path, nil)
	r.RemoteAddr = "127.0.0.1:33333"
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	if w.Code != 200 {
		t.Fatal("страница перенесённой библиотеки", path, w.Code)
	}
	return w.Body.String()
}

func TestMigrationQueue(t *testing.T) {
	ctx := t.Context()
	// Эта же копия прошла через потерю ответа PUT и разрыв соединения с БД.
	dir := os.Getenv("AFTERLINK_RETRY_COPY")
	id := rehearsalAddress(t, 81777).ArticleID()
	l := rehearse(t, dir)
	card, err := l.Card(ctx, id)
	if err != nil || !card.Busy || card.Latest.State != "queued" || card.Current.ID != 0 || card.Heartbeat != nil {
		t.Fatal("потеряна очередь или осталась аренда", err)
	}
	page := migratedPage(t, l, "/articles/"+string(id))
	if strings.Contains(page, `id="upload-html"`) || strings.Contains(page, "отправьте тот же HTML") || !strings.Contains(page, "work-once") {
		t.Error("вместо продолжения из очереди предложена повторная передача HTML")
	}
	if _, ok, err := l.ClaimWork(ctx, 1000); err != nil || ok || !card.Paused {
		t.Fatal("потеряна пауза одиночного задания", err)
	}
	if !strings.Contains(migratedPage(t, l, "/processing"), `action="/processing/batches/2/resume"`) {
		t.Error("нет кнопки продолжения одиночного задания после переноса")
	}
	rehearsalCheck(t, l.ControlBatch(ctx, card.Latest.BatchID, "resume", 1001))
	if ok, err := worker.WorkOnce(ctx, l, &httpclient.Client{Transport: noPublisher{t}, Policy: httpclient.DefaultPolicy()}); err != nil || !ok {
		t.Fatal("продолжение ручной публикации", ok, err)
	}
	card, err = l.Card(ctx, id)
	if err != nil || !card.ManualPair || card.Current.HTML.ID != 1 || card.Current.MD.ID <= 1 || card.Busy {
		t.Fatal("повторное использование HTML", err)
	}
	if n, err := l.UpdateIndex(ctx); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	if _, err := l.QueueRebuild(ctx, id, card.Current.ID); err != nil {
		t.Fatal(err)
	}
	if ok, err := worker.WorkOnce(ctx, l, &httpclient.Client{Transport: noPublisher{t}}); err != nil || !ok {
		t.Fatal("пересборка", err)
	}
	if card, err := l.Card(ctx, id); err != nil || card.Latest.ID <= 1 || len(card.History) != 2 {
		t.Fatal("генераторы ID", err)
	}
}

func TestMigrationManualCheckpoint(t *testing.T) {
	ctx, dir := t.Context(), sourceDir(t)
	s, err := store.Open(ctx, dir, false)
	rehearsalCheck(t, err)
	id, _, err := s.AddArticle(ctx, rehearsalAddress(t, 42), 1)
	rehearsalCheck(t, err)
	h, err := archive.Put(ctx, dir, id, "html", "manual", []byte(migratedHTML))
	rehearsalCheck(t, err)
	rehearsalCheck(t, s.EnqueueBrowser(ctx, h, 2))
	ms := int64(3)
	clock := func() time.Time { return time.UnixMilli(ms) }
	j, err := s.Claim(ctx, clock)
	rehearsalCheck(t, err)
	h.ID = j.HTMLID
	rehearsalCheck(t, s.Checkpoint(ctx, &j, h, source.Metadata{Title: "Обновление"}, clock))
	rehearsalCheck(t, s.ControlBatch(ctx, j.BatchID, "stop", ms))
	ms += 60001
	if next, err := s.Claim(ctx, clock); err != nil || next.Token != "" {
		t.Fatal("остановка после сохранения HTML", err)
	}
	const warning = "Не все изображения скачаны. Можно дозагрузить позже."
	_, err = s.EnqueueCard(ctx, id, "images", 0, j.SnapshotID, nil, ms)
	rehearsalCheck(t, err)
	images, err := s.Claim(ctx, clock)
	rehearsalCheck(t, err)
	rehearsalCheck(t, s.FinishImages(ctx, images, warning, clock))
	_, err = s.EnqueueCard(ctx, id, "process", 0, j.SnapshotID, nil, ms)
	rehearsalCheck(t, err)
	genericDiscoveries(t, s)
	rehearsalCheck(t, s.Close())
	l := rehearse(t, dir)
	t.Run("generic discoveries", func(t *testing.T) { checkGenericDiscoveries(t, l) })
	if ok, err := worker.WorkOnce(ctx, l, &httpclient.Client{Transport: noPublisher{t}, Policy: httpclient.DefaultPolicy()}); err != nil || !ok {
		t.Fatal("продолжение из ручного HTML", err)
	}
	c, err := l.Card(ctx, id)
	if err != nil || !c.ManualPair || c.Current.HTML != h || c.Latest.Operation != "process" || c.Latest.State != "succeeded" || len(c.History) != 2 {
		t.Fatal("потерян исходный ручной HTML или история", err)
	}
	if !strings.Contains(migratedPage(t, l, "/processing"), warning) {
		t.Fatal("потеряно предупреждение о дозагрузке")
	}
}

type migratedFeeds struct{ t *testing.T }

func (m migratedFeeds) RoundTrip(r *http.Request) (*http.Response, error) {
	var body, mime string
	switch r.URL.String() {
	case "https://rss.example/list":
		mime = "application/rss+xml"
		body = `<rss version="2.0"><channel><item><guid>2</guid><link>` + genericPost + `/</link></item><item><guid>1</guid><link>` + genericPost + `</link></item></channel></rss>`
	case "https://atom.example/list":
		mime = "application/atom+xml"
		body = `<feed xmlns="http://www.w3.org/2005/Atom"><entry><link href="` + genericPost + `"/></entry><entry><link href="` + genericPost + `/"/></entry></feed>`
	default:
		m.t.Fatal("запрошена не лента")
	}
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {mime}}, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func checkGenericDiscoveries(t *testing.T, l *postgres.Library) {
	ctx := t.Context()
	filter := store.InboxFilter{State: "all", Sort: "seen", Page: 1}
	before, err := l.Inbox(ctx, filter)
	rehearsalCheck(t, err)
	if len(before.Items) != 2 || before.Items[0].Decision != "saved" || before.Items[0].ArticleID == "" ||
		!before.Items[1].Supported || before.Items[1].Decision != "skipped" || before.Items[1].ArticleID != "" {
		t.Fatal("старая находка недоступна для сохранения")
	}
	conn, _ := targetPair(t)
	var ok bool
	rehearsalCheck(t, conn.QueryRow(ctx, `SELECT last_value=2 AND is_called FROM public.subscriptions_subscription_id_seq`).Scan(&ok))
	if !ok {
		t.Fatal("не выровнен генератор ID подписок")
	}
	var key string
	rehearsalCheck(t, conn.QueryRow(ctx, `SELECT identity FROM public.discoveries WHERE discovery_id=1`).Scan(&key))
	if key != "url:"+genericPost {
		t.Fatal("перенос или просмотр изменил прежний ключ")
	}
	rehearsalCheck(t, l.DecideDiscovery(ctx, 1, "skipped", "save", 60))
	client := &httpclient.Client{Now: func() time.Time { return time.UnixMilli(100) }, Policy: httpclient.DefaultPolicy(), Transport: migratedFeeds{t}}
	for _, id := range []int64{1, 2} {
		rehearsalCheck(t, l.ControlFeed(ctx, id, 1, "enable", 90))
		_, err := feeds.PollOne(ctx, l, client, id, 0)
		rehearsalCheck(t, err)
	}
	after, err := l.Inbox(ctx, filter)
	rehearsalCheck(t, err)
	if len(after.Items) != 2 {
		t.Fatal("повтор выпуска создал или потерял находку")
	}
	for i, raw := range []string{genericPost + "/", genericPost} {
		a, err := source.Resolve(raw)
		rehearsalCheck(t, err)
		d := after.Items[i]
		if d.ID != int64(2-i) || d.ArticleID != a.ArticleID() || d.Decision != "saved" || len(d.Feeds) != 2 || d.LastSeen != 100 {
			t.Fatal("изменились привязка, решение или происхождения", d.ID)
		}
		for _, f := range d.Feeds {
			if f.FirstSeen != map[int64]int64{1: 10, 2: 30}[f.ID] || f.LastSeen != 100 {
				t.Fatal("потеряны даты наблюдений", f.ID)
			}
		}
	}
	rehearsalCheck(t, conn.QueryRow(ctx, `SELECT (SELECT count(*)=4 FROM public.feed_keys) AND (SELECT count(*)=4 FROM public.feed_seen)
		AND (SELECT count(*)=4 FROM public.subscription_seen WHERE subscription_id=feed_id)
		AND (SELECT count(*)=2 FROM public.articles WHERE adapter='notes.example')
		AND NOT EXISTS(SELECT FROM public.jobs j JOIN public.articles a ON a.id=j.article_id WHERE a.adapter='notes.example')`).Scan(&ok))
	if !ok {
		t.Fatal("дубли наблюдений, ключей, статей или лишние задания")
	}
}

type swappedTarget struct {
	postgres.Objects
	puts int
}

func (b *swappedTarget) Open(ctx context.Context, key string) (io.ReadCloser, error) {
	if b.puts != 0 && key == "afterlink-library" {
		return io.NopCloser(strings.NewReader("other installation")), nil
	}
	return b.Objects.Open(ctx, key)
}
func (b *swappedTarget) PutIfAbsent(ctx context.Context, key string, data []byte) error {
	if strings.HasPrefix(key, "objects/") {
		b.puts++
	}
	return b.Objects.PutIfAbsent(ctx, key, data)
}
func TestMigrationSwap(t *testing.T) {
	ctx := t.Context()
	dir, _ := pendingBrowser(t)
	s, err := store.Open(ctx, dir, false)
	rehearsalCheck(t, err)
	a := rehearsalAddress(t, 81778)
	id, _, err := s.AddArticle(ctx, a, 126)
	rehearsalCheck(t, err)
	h, err := archive.Put(ctx, dir, id, "html", "manual", []byte(`<article data-article-id="81778"><h1>Проверка</h1><div id="post-content-body"><p>Подмена</p></div></article>`))
	rehearsalCheck(t, err)
	rehearsalCheck(t, s.EnqueueBrowser(ctx, h, 127))
	rehearsalCheck(t, s.Close())
	p, err := Prepare(ctx, dir)
	rehearsalCheck(t, err)
	c, b := targetPair(t)
	swapped := &swappedTarget{Objects: b}
	if err := p.Transfer(ctx, c, swapped); !errors.Is(err, postgres.ErrBinding) || swapped.puts != 1 {
		t.Fatal("запись после подмены бакета", swapped.puts, err)
	}
}

func testChangedRows(t *testing.T, dir string) {
	ctx := t.Context()
	p, err := Prepare(ctx, dir)
	rehearsalCheck(t, err)
	c, _ := targetPair(t)
	for _, query := range []string{
		`UPDATE public.articles SET seq=seq+1000`,
		`UPDATE public.articles SET current_snapshot_id=2 WHERE current_snapshot_id=3`,
		`UPDATE public.artifacts SET id=id+1000 WHERE archived_mime IS NOT NULL`,
		`DELETE FROM public.images`,
		`UPDATE public.batches SET state='stopped' WHERE id=1`,
		`UPDATE public.jobs SET batch_id=NULL WHERE job_no=1`,
		`UPDATE public.jobs SET metadata='{"Title":"Подмена"}' WHERE checkpoint_id IS NOT NULL AND finished_at IS NULL`,
		`INSERT INTO public.outbox(article_id,revision,snapshot_id) SELECT article_id,revision+1,snapshot_id FROM public.outbox`,
		`UPDATE public.articles SET revision=revision+1 WHERE revision>0`,
		`DELETE FROM public.outbox`,
		`UPDATE public.outbox SET delivered_at=NULL`,
		`UPDATE public.jobs SET attempts=attempts+1 WHERE next_at>0`,
		`UPDATE public.jobs SET legacy_error='HTTP 500' WHERE legacy_error IS NOT NULL`,
		`UPDATE public.schedules SET cursor=cursor+1`,
		`UPDATE public.timer_runs SET run_at=run_at+1`,
		`INSERT INTO public.http_limits VALUES ('extra',123,'spacing')`,
		`INSERT INTO public.sources(source_id,name,home_url,host,path_prefix) VALUES(1,'Сайт','https://example.org/','example.org','/')`,
		`UPDATE public.subscriptions SET name='Другая лента'`,
		`UPDATE public.subscriptions SET revision=revision+1`,
		`DELETE FROM public.subscription_seen`,
		`UPDATE public.feeds SET next_poll_at=next_poll_at+1`,
		`UPDATE public.feed_seen SET first_seen_at=1`,
		`DELETE FROM public.feed_keys`,
		`UPDATE public.discoveries SET title='Другая статья'`,
		`UPDATE public.discoveries SET decision='skipped' WHERE decision='new'`,
		`UPDATE public.discovery_origins SET last_seen_at=last_seen_at+1`,
	} {
		t.Run(query, func(t *testing.T) {
			tx, err := c.Begin(ctx)
			rehearsalCheck(t, err)
			defer func() { _ = tx.Rollback(ctx) }()
			tag, err := tx.Exec(ctx, query)
			if err != nil || tag.RowsAffected() == 0 {
				t.Fatal("не внесено контрольное расхождение", err)
			}
			if err := p.verifyRows(ctx, tx); !errors.Is(err, store.ErrConflict) {
				t.Fatal("не обнаружено расхождение", err)
			}
		})
	}
}

type changedFeedTarget struct {
	postgres.Objects
	conn    *pgx.Conn
	changed bool
}

func (b *changedFeedTarget) PutIfAbsent(ctx context.Context, key string, data []byte) error {
	if err := b.Objects.PutIfAbsent(ctx, key, data); err != nil {
		return err
	}
	if !b.changed && strings.HasPrefix(key, "objects/") {
		tag, err := b.conn.Exec(ctx, `WITH moved AS (UPDATE public.feeds SET feed_id=8 WHERE feed_id=7 RETURNING feed_id)
			UPDATE public.subscriptions SET feed_id=moved.feed_id,subscription_id=moved.feed_id FROM moved WHERE subscriptions.feed_id=7`)
		b.changed = tag.RowsAffected() == 1
		return err
	}
	return nil
}

func TestMigrationMismatch(t *testing.T) {
	ctx := t.Context()
	dir, _ := pendingBrowser(t)
	s, err := store.Open(ctx, dir, false)
	rehearsalCheck(t, err)
	_, err = s.Writer.ExecContext(ctx, `INSERT INTO sources(source_id,name,home_url) VALUES(1,'Наука','https://habr.com/');
		INSERT INTO source_scopes VALUES(1,'habr.com','/ru/');
		INSERT INTO feeds(feed_id,url) VALUES(7,'https://delivery.example/list');
		INSERT INTO subscriptions VALUES(1,1,7,'paused',NULL,NULL)`)
	rehearsalCheck(t, err)
	rehearsalCheck(t, s.Close())
	p, err := Prepare(ctx, dir)
	rehearsalCheck(t, err)
	c, b := targetPair(t)
	target := &changedFeedTarget{Objects: b, conn: c}
	if err := p.Transfer(ctx, c, target); !target.changed || !errors.Is(err, store.ErrConflict) {
		t.Fatal("подмена ID ленты при неизменном количестве", target.changed, err)
	}
	if _, err := postgres.Open(ctx, c, b); !errors.Is(err, postgres.ErrBinding) {
		t.Fatal("открыт импорт с расхождением ID", err)
	}
}

type interruptedTarget struct {
	postgres.Objects
	conn   *pgx.Conn
	t      *testing.T
	failed bool
	loseDB bool
}

func (b *interruptedTarget) PutIfAbsent(ctx context.Context, key string, data []byte) error {
	if b.conn.PgConn().TxStatus() != 'I' || b.conn.PgConn().IsBusy() {
		b.t.Fatal("PUT при открытом SQL-запросе")
	}
	if strings.HasPrefix(key, "objects/") {
		if _, err := postgres.Open(ctx, b.conn, b.Objects); err == nil {
			b.t.Fatal("открыт незавершённый импорт")
		}
		if err := b.Objects.PutIfAbsent(ctx, key, data); err != nil {
			return err
		}
		b.failed = true
		if b.loseDB {
			return b.conn.Close(ctx)
		}
		return io.ErrUnexpectedEOF
	}
	return b.Objects.PutIfAbsent(ctx, key, data)
}

func TestMigrationInterrupted(t *testing.T)     { interruptedMigration(t, false) }
func TestMigrationDatabaseFailure(t *testing.T) { interruptedMigration(t, true) }

func interruptedMigration(t *testing.T, loseDB bool) {
	ctx := t.Context()
	dir := os.Getenv("AFTERLINK_RETRY_COPY")
	if !loseDB {
		src, _ := pendingBrowser(t)
		rehearsalCheck(t, os.Rename(src, dir))
	}
	p, err := Prepare(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	c, b := targetPair(t)
	interrupted := &interruptedTarget{Objects: b, conn: c, t: t, loseDB: loseDB}
	if err := p.Transfer(ctx, c, interrupted); err == nil || !interrupted.failed {
		t.Fatal("не прерван PUT", err)
	}
	c, b = targetPair(t)
	if _, err := postgres.Open(ctx, c, b); !errors.Is(err, postgres.ErrBinding) {
		t.Fatal("частичная установка", err)
	}
	if err := p.Transfer(ctx, c, b); err == nil {
		t.Fatal("повтор на непустой цели")
	}
}
