//go:build slice

package postgres

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jtprogru/afterlink/internal/archive"
	"github.com/jtprogru/afterlink/internal/article"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
	"github.com/jtprogru/afterlink/internal/worker"
)

type coldManifest struct {
	Library, Build, DumpSHA256, ArticlesSHA256, FeedsSHA256 string
	Schema                                                  int
	Created                                                 time.Time
	Stats                                                   ArchiveStats
	Objects                                                 []store.Artifact
	Snapshots, Unfinished                                   int
	LastFeed, LastDiscovery                                 int64
}

type coldFiles struct{ *os.Root }

func coldName(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:]) + ".blob"
}
func (f coldFiles) Open(ctx context.Context, key string) (io.ReadCloser, error) {
	return f.Root.Open(coldName(key))
}
func (f coldFiles) save(name string, data []byte) error {
	file, err := f.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, err = file.Write(data)
	return errors.Join(err, file.Sync(), file.Close())
}
func (f coldFiles) digest(name string) string {
	r, err := f.Root.Open(name)
	if err != nil {
		return ""
	}
	h := sha256.New()
	n, err := io.Copy(h, r)
	if err = errors.Join(err, r.Close()); err != nil || n == 0 {
		return ""
	}
	return hex.EncodeToString(h.Sum(nil))
}
func coldDir(t *testing.T) coldFiles {
	t.Helper()
	dir := os.Getenv("AFTERLINK_COLD_DIR")
	info, err := os.Lstat(dir)
	if !filepath.IsAbs(dir) || err != nil || !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		t.Fatal("для проверки восстановления выполните make storage-restore")
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	return coldFiles{root}
}
func catalogState(t *testing.T, c *pgx.Conn) ([]byte, int, int) {
	t.Helper()
	var urls string
	var versions, jobs int
	err := c.QueryRow(t.Context(), `SELECT string_agg(url||chr(10),'' ORDER BY seq),(SELECT count(*) FROM snapshots),(SELECT count(*) FROM jobs WHERE finished_at IS NULL) FROM articles`).Scan(&urls, &versions, &jobs)
	if err != nil || jobs == 0 || versions < 2 {
		t.Fatal("неполный набор", err)
	}
	return []byte(urls), versions, jobs
}
func checkExports(t *testing.T, l *Library, f coldFiles, urls []byte) {
	t.Helper()
	ctx := t.Context()
	var articles, feeds bytes.Buffer
	if _, err := l.ExportArticles(ctx, &articles); err != nil || !bytes.Equal(articles.Bytes(), urls) {
		t.Fatal("адреса статей расходятся с каталогом", err)
	}
	if count, _, err := l.ExportFeeds(ctx, &feeds, ""); err != nil || count == 0 {
		t.Fatal("выгрузка подписок", err)
	}
	for name, data := range map[string][]byte{"articles.txt": articles.Bytes(), "feeds.json": feeds.Bytes()} {
		original, err := f.ReadFile(name)
		if err != nil || !bytes.Equal(data, original) {
			t.Fatal("выгрузка не совпадает с копией", name, err)
		}
	}
}

// Оставляем локальную пересборку в очереди до снятия дампа.
func TestColdQueueRebuild(t *testing.T) {
	ctx := t.Context()
	l, err := Open(ctx, connectSlice(t, ctx), sliceBucket(t, "afterlink-slice"))
	if err != nil {
		t.Fatal(err)
	}
	a, _ := source.Resolve("https://habr.com/ru/articles/75129/")
	c, err := l.Card(ctx, a.ArticleID())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.QueueRebuild(ctx, c.ID, c.Current.ID); err != nil {
		t.Fatal(err)
	}
	// Максимальные ID исчезнут до дампа, но пересчитывать последовательности по max(id) нельзя.
	second, err := l.Session(ctx, connectSlice(t, ctx))
	if err != nil {
		t.Fatal(err)
	}
	s := &deletionSlice{t, ctx, l, second, fixtureTime}
	feed := s.archive("cold", 117001, 117002)
	s.must(l.SetReaction(ctx, s.discovery(117001), "none", "dislike"))
	s.confirm(s.preview(feed), nil)
}

func TestColdExport(t *testing.T) {
	ctx := t.Context()
	f := coldDir(t)
	conn := connectSlice(t, ctx)
	l, err := Open(ctx, conn, sliceBucket(t, "afterlink-slice"))
	if err != nil {
		t.Fatal(err)
	}
	urls, versions, jobs := catalogState(t, conn)
	checkExports(t, l, f, urls)
	m := coldManifest{Library: l.id, Build: "afterlink-slice", Schema: SchemaVersion, Created: time.Now().UTC(), DumpSHA256: f.digest("postgres.dump"), ArticlesSHA256: f.digest("articles.txt"), FeedsSHA256: f.digest("feeds.json"), Snapshots: versions, Unfinished: jobs}
	if err := conn.QueryRow(ctx, `SELECT (SELECT last_value FROM public.feeds_feed_id_seq),
		(SELECT last_value FROM public.discoveries_discovery_id_seq)`).Scan(&m.LastFeed, &m.LastDiscovery); err != nil {
		t.Fatal(err)
	}
	if m.DumpSHA256 == "" || m.ArticlesSHA256 == "" || m.FeedsSHA256 == "" {
		t.Fatal("не удалось прочитать дамп или выгрузки")
	}
	m.Stats, err = l.WalkArchive(ctx, func(a store.Artifact, data []byte) error {
		if err := f.save(coldName(a.Key), data); err != nil {
			return err
		}
		if _, err := archive.ReadBlobVerified(ctx, f, a); err != nil {
			return err
		}
		m.Objects = append(m.Objects, a)
		return nil
	})
	if err != nil || m.Stats.Unreferenced != 0 {
		t.Fatal("неполная копия", err, m.Stats)
	}
	data, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.save("manifest.json", data); err != nil {
		t.Fatal(err)
	}
	t.Logf("снимки=%d, незавершённые задания=%d, объекты=%d, байт=%d, резервы без PUT=%d", versions, jobs, m.Stats.Objects, m.Stats.Bytes, m.Stats.NotUploaded)
}

func (m coldManifest) matchesExports(f coldFiles) bool {
	return m.ArticlesSHA256 != "" && m.FeedsSHA256 != "" &&
		m.ArticlesSHA256 == f.digest("articles.txt") && m.FeedsSHA256 == f.digest("feeds.json")
}

func (f coldFiles) manifest(t *testing.T) coldManifest {
	t.Helper()
	data, err := f.ReadFile("manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	var m coldManifest
	if err := json.Unmarshal(data, &m); err != nil || m.Schema != SchemaVersion || len(m.Objects) < 2 ||
		m.DumpSHA256 == "" || m.DumpSHA256 != f.digest("postgres.dump") || !m.matchesExports(f) {
		t.Fatal("манифест", err)
	}
	return m
}

func TestColdVerify(t *testing.T) {
	f := coldDir(t)
	m := f.manifest(t)
	// Испортить только отдельную копию экспортов, не сам комплект.
	for name, other := range map[string]string{"articles.txt": "feeds.json", "feeds.json": "articles.txt"} {
		root, err := os.OpenRoot(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = root.Close() })
		test := coldFiles{root}
		data, err := f.ReadFile(other)
		if err != nil {
			t.Fatal(err)
		}
		if err := test.save(other, data); err != nil {
			t.Fatal(err)
		}
		if m.matchesExports(test) {
			t.Fatal("не замечен пропуск", name)
		}
		if err := test.save(name, []byte("broken")); err != nil || m.matchesExports(test) {
			t.Fatal("проверка повреждения", name, err)
		}
	}
}

func TestColdRestore(t *testing.T) {
	ctx := t.Context()
	f := coldDir(t)
	conn := connectSlice(t, ctx)
	target := sliceBucket(t, "afterlink-slice")
	m := f.manifest(t)
	if _, err := Open(ctx, conn, target); !errors.Is(err, ErrBinding) {
		t.Fatal("восстановление ещё не завершено", err)
	}
	for _, damage := range []string{
		`UPDATE public.discoveries SET origin_removed=true WHERE discovery_id=(SELECT min(discovery_id) FROM public.discovery_origins)`,
		`DELETE FROM public.discovery_origins WHERE discovery_id=(SELECT min(discovery_id) FROM public.discovery_origins)`,
	} {
		if _, err := conn.Exec(ctx, "BEGIN; "+damage); err != nil {
			t.Fatal(err)
		}
		err := RestoreArchive(ctx, conn, target, m.Library, m.Objects, f)
		if _, rollbackErr := conn.Exec(ctx, "ROLLBACK"); rollbackErr != nil || !errors.Is(err, store.ErrConflict) {
			t.Fatal("неверное происхождение в копии", err, rollbackErr)
		}
	}
	if err := RestoreArchive(ctx, conn, target, m.Library, m.Objects[1:], f); err == nil {
		t.Fatal("пропущен объект")
	}
	if err := RestoreArchive(ctx, conn, target, m.Library, m.Objects, corruptCopy{f, m.Objects[len(m.Objects)-1].Key}); err == nil {
		t.Fatal("принята испорченная копия")
	}
	if empty, err := target.Empty(ctx); !empty || err != nil {
		t.Fatal("запись до сверки", err)
	}
	// Only the freshly restored, isolated database: pre-backup workers cannot own work here.
	if _, err := conn.Exec(ctx, `UPDATE jobs SET lease_until=clock_timestamp(),token=gen_random_uuid()::text WHERE finished_at IS NULL AND token IS NOT NULL;
		UPDATE outbox SET lease_until=NULL,token=NULL WHERE delivered_at IS NULL;
		UPDATE feeds SET lease_token=NULL,lease_until=NULL WHERE lease_token IS NOT NULL`); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if err := RestoreArchive(ctx, conn, target, m.Library, m.Objects, f); err != nil {
		t.Fatal(err)
	}
	l, err := Open(ctx, conn, target)
	if err != nil {
		t.Fatal(err)
	}
	t.Log("возврат объектов и открытие", time.Since(start))
	var feed, discovery int64
	err = conn.QueryRow(ctx, `SELECT nextval('public.feeds_feed_id_seq'), nextval('public.discoveries_discovery_id_seq')`).Scan(&feed, &discovery)
	if err != nil || feed <= m.LastFeed || discovery <= m.LastDiscovery {
		t.Fatalf("повтор ID после восстановления: подписки %d → %d, находки %d → %d: %v", m.LastFeed, feed, m.LastDiscovery, discovery, err)
	}
	kept, err := l.Inbox(ctx, store.InboxFilter{State: "new", Sort: "source", Page: 1, Reaction: "dislike"})
	if err != nil || len(kept.Items) != 1 || kept.Items[0].URL != "https://habr.com/ru/articles/117001/" || !kept.Items[0].OriginRemoved || len(kept.Items[0].Feeds) != 0 {
		t.Fatal("потеряна оценённая находка без подписок", kept, err)
	}
	// Вернуть исходный набор из семи находок для общей проверки истории и расширения отметок.
	if _, err := conn.Exec(ctx, `DELETE FROM public.discoveries WHERE discovery_id=$1`, kept.Items[0].ID); err != nil {
		t.Fatal(err)
	}
	page, err := l.Inbox(ctx, store.InboxFilter{State: "saved", Sort: "seen", Page: 1, Reaction: "like"})
	if err != nil || len(page.Items) != 1 || page.Items[0].Title != "Статья 99502" || page.Items[0].Decision != "skipped" {
		t.Fatal("оценка после привязки и восстановления", page, err)
	}
	if err := RestoreArchive(ctx, conn, target, m.Library, m.Objects, f); err == nil {
		t.Fatal("повтор поверх занятой цели")
	}
	var objects []store.Artifact
	stats, err := l.WalkArchive(ctx, func(a store.Artifact, _ []byte) error { objects = append(objects, a); return nil })
	if err != nil || stats != m.Stats || !reflect.DeepEqual(objects, m.Objects) {
		t.Fatal("состав архива", err, stats)
	}
	urls, versions, jobs := catalogState(t, conn)
	checkExports(t, l, f, urls)
	if versions != m.Snapshots || jobs != m.Unfinished {
		t.Fatal("каталог или история", err)
	}
	addr, _ := source.Resolve("https://habr.com/ru/articles/75129/")
	id := addr.ArticleID()
	before, err := l.Card(ctx, id)
	if err != nil || !before.Busy || before.Latest.Operation != "rebuild" {
		t.Fatal("потеряно задание пересборки", err)
	}
	if taken, err := worker.WorkOnce(ctx, l, offlineRebuildClient(t)); err != nil || !taken {
		t.Fatal("пересборка из копии", err)
	}
	after, err := l.Card(ctx, id)
	if err != nil || after.Busy || after.Current.HTML != before.Current.HTML || after.Current.MD.ID == before.Current.MD.ID || after.Current.MD.SHA256 != before.Current.MD.SHA256 {
		t.Fatal("пересборка после восстановления не сохранила HTML или текст", err)
	}
	if _, _, err := l.ReadImage(ctx, id, after.Current.ID, article.ImageHash("https://habrastorage.org/a.png")); err != nil {
		t.Fatal("изображения после пересборки", err)
	}
	// Отложенная работа после восстановления не становится захваченной или готовой раньше срока.
	pending, _ := source.Resolve("https://habr.com/ru/articles/99103/")
	card, err := l.Card(ctx, pending.ArticleID())
	if err != nil || card.Latest.State != "retry_wait" || card.Latest.Attempts != 1 || card.Latest.NextAt == 0 || !card.Busy {
		t.Fatal("потеряно ожидание повтора", err)
	}
	if _, ok, err := l.ClaimWork(ctx, card.Latest.NextAt-1); err != nil || ok {
		t.Fatal("преждевременный повтор из копии", err)
	}
	job, ok, err := l.ClaimWork(ctx, card.Latest.NextAt)
	if err != nil || !ok || job.JobID != card.Latest.ID || job.Attempts != 1 || job.ImagesOnly {
		t.Fatal("повтор из копии", err)
	}
	if cancelled, err := l.DeferDownload(ctx, job.Publication, card.Latest.NextAt+1000, "", 0, nil); cancelled || err != nil {
		t.Fatal("отмена при переносе задания", cancelled, err)
	}
	if data, _, err := l.ReadImage(ctx, card.ID, card.Current.ID, article.ImageHash("https://habrastorage.org/diagram.png")); err != nil || !bytes.Equal(data, chart(t, 155)) {
		t.Fatal("дозагруженная картинка из копии", err)
	}
	checkFeedHistory(t, ctx, l)
	checkRestoredSchedule(t, ctx, l)
	var old int64
	if err := conn.QueryRow(ctx, `SELECT min(id) FROM snapshots WHERE article_id=$1`, id).Scan(&old); err != nil {
		t.Fatal(err)
	}
	if b, err := l.ReadSnapshot(ctx, id, old, "html"); err != nil || !bytes.Contains(b, []byte("Автозагрузка")) {
		t.Fatal("контрольная точка", err)
	}
	if b, kind, err := l.ReadImage(ctx, id, old, article.ImageHash("https://habrastorage.org/a.png")); err != nil || kind != "image/png" || len(b) == 0 {
		t.Fatal("картинка", err)
	}
	if _, ok, err := l.FindFirst(ctx, "обновление"); err != nil || ok {
		t.Fatal("перенесён поисковый индекс", err)
	}
	start = time.Now()
	queued, err := l.QueueMissingIndex(ctx)
	if err != nil || queued == 0 {
		t.Fatal("нет заданий для пересборки", err)
	}
	n, err := l.UpdateIndex(ctx)
	if err != nil || n == 0 {
		t.Fatal("пересборка", err)
	}
	if hit, ok, err := l.FindFirst(ctx, "обновление"); err != nil || !ok || hit.ID != id {
		t.Fatal("поиск после восстановления", err)
	}
	if more, err := l.QueueMissingIndex(ctx); err != nil || more != 0 {
		t.Fatal("индекс не восстановлен", more, err)
	}
	t.Log("восстановление поиска", time.Since(start), "событий", n)
	var operation string
	if err := conn.QueryRow(ctx, `SELECT operation_id FROM jobs WHERE finished_at IS NULL AND html_confirmed AND NOT md_confirmed`).Scan(&operation); err != nil {
		t.Fatal(err)
	}
	taken, err := l.Reclaim(ctx, operation)
	if err != nil {
		t.Fatal(err)
	}
	if err := l.RetryManual(ctx, taken, nil); err != nil {
		t.Fatal("Markdown из HTML холодной копии", err)
	}
	version, err := l.Publish(ctx, taken)
	if err != nil {
		t.Fatal("продолжение из копии", err)
	}
	if again, err := l.Publish(ctx, taken); err != nil || again != version {
		t.Fatal("повтор публикации", err)
	}
	if n, err := l.UpdateIndex(ctx); err != nil || n != 1 {
		t.Fatal("повтор доставки", n, err)
	}
	if hit, ok, err := l.FindFirst(ctx, "Уцелевший"); err != nil || !ok || hit.SnapshotID != version {
		t.Fatal("цитата после продолжения", err)
	}
}

func checkRestoredSchedule(t *testing.T, ctx context.Context, l *Library) {
	t.Helper()
	p, err := l.ActiveSchedule(ctx)
	if err != nil || p == nil || p.Cursor != p.Boundary+1 || p.NextAt != 700000 || p.Cap != 2 || p.Zone != "UTC" {
		t.Fatal("расписание из копии", p, err)
	}
	var batch int64
	err = l.conn.QueryRow(ctx, `SELECT batch_id FROM timer_runs WHERE schedule_id=$1 AND scheduled_at=640000
		AND first_seq=$2 AND last_seq=$2 AND (SELECT count(*) FROM timer_runs)=6`, p.ID, p.Cursor).Scan(&batch)
	if err != nil {
		t.Fatal("история расписания из копии", err)
	}
	a, _ := source.Resolve("https://habr.com/ru/articles/99406/")
	c, err := l.Card(ctx, a.ArticleID())
	if err != nil || !c.Busy || !c.Paused || c.Latest.State != "queued" {
		t.Fatal("потеряна пауза", err)
	}
	next := queueArticle(t, ctx, l, "99407")
	if reason, err := l.Tick(ctx, p.NextAt); err != nil || reason != "overlap" {
		t.Fatal("пауза не блокирует таймер", reason, err)
	}
	if err := l.ControlBatch(ctx, batch, "resume", p.NextAt); err != nil {
		t.Fatal(err)
	}
	if err := l.ControlBatch(ctx, batch, "stop", p.NextAt); err != nil {
		t.Fatal(err)
	}
	if reason, err := l.Tick(ctx, p.NextAt+60000); err != nil || reason != "scheduled" {
		t.Fatal("продолжение расписания", reason, err)
	}
	var valid bool
	err = l.conn.QueryRow(ctx, `SELECT cursor=$1 AND (SELECT count(*) FROM jobs WHERE article_id=$2 AND cancelled)=1
		AND (SELECT count(*) FROM jobs WHERE article_id=$3 AND finished_at IS NULL)=1
		AND (SELECT count(*) FROM jobs WHERE batch_id IS NOT NULL AND finished_at IS NULL)=1 FROM schedules WHERE enabled`,
		p.Cursor+1, a.ArticleID(), next.ArticleID()).Scan(&valid)
	if err != nil || !valid {
		t.Fatal("потеря или дубль задания после восстановления", err)
	}
}

type corruptCopy struct {
	coldFiles
	bad string
}

func (c corruptCopy) Open(ctx context.Context, key string) (io.ReadCloser, error) {
	if key == c.bad {
		return io.NopCloser(strings.NewReader("broken")), nil
	}
	return c.coldFiles.Open(ctx, key)
}
