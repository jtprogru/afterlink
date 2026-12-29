//go:build slice

package postgres

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jtprogru/afterlink/internal/rustfs"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

const fixtureTime int64 = 1735689600000 // 2025-01-01 UTC

func (l *Library) sliceConn() *pgx.Conn { return l.conn.(*pgx.Conn) }

func connectSlice(t *testing.T, ctx context.Context) *pgx.Conn {
	t.Helper()
	cfg, err := pgx.ParseConfig("sslmode=disable")
	if err != nil || cfg.Host != "127.0.0.1" || cfg.Database != "afterlink_slice" || cfg.User != "afterlink" || cfg.Port == 15432 || len(cfg.Fallbacks) != 0 || os.Getenv("S3_BUCKET") != "afterlink-slice" {
		t.Fatal("для одноразового стенда выполните make storage-slice")
	}
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		t.Fatal("не удалось подключиться к одноразовой БД")
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

func sliceBucket(t *testing.T, name string) *rustfs.Client {
	t.Helper()
	c, err := rustfs.New(os.Getenv("AWS_ENDPOINT_URL_S3"), name, os.Getenv("AWS_ACCESS_KEY_ID"), os.Getenv("AWS_SECRET_ACCESS_KEY"))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestSlice(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	conn := connectSlice(t, ctx)
	bucket := sliceBucket(t, "afterlink-slice")
	other := sliceBucket(t, "afterlink-other")
	if _, err := Open(ctx, conn, bucket); err == nil {
		t.Fatal("открыта пустая установка")
	}
	if err := Init(ctx, conn, bucket); err != nil {
		t.Fatal(err)
	}
	if err := Init(ctx, conn, other); err == nil {
		t.Fatal("повторная инициализация")
	}
	if empty, err := other.Empty(ctx); err != nil || !empty {
		t.Fatal("изменён другой бакет", err)
	}
	if _, err := Open(ctx, conn, other); !errors.Is(err, ErrBinding) {
		t.Fatal("отсутствие маркера", err)
	}
	if err := other.PutIfAbsent(ctx, markerKey, marker("00000000000000000000000000000000")); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(ctx, conn, other); !errors.Is(err, ErrBinding) {
		t.Fatal("чужой маркер", err)
	}
	l, err := Open(ctx, conn, bucket)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.Session(ctx, conn); !errors.Is(err, store.ErrInvalid) {
		t.Fatal("повторное использование занятого соединения", err)
	}
	second, err := l.Session(ctx, connectSlice(t, ctx))
	if err != nil {
		t.Fatal(err)
	}
	addr, err := source.Resolve("https://habr.com/ru/articles/42/")
	if err != nil {
		t.Fatal(err)
	}
	wrong := *l
	wrong.objects = other
	if _, err := wrong.Session(ctx, second.sliceConn()); !errors.Is(err, ErrBinding) {
		t.Fatal("новая сессия открыта с чужим бакетом", err)
	}
	if _, err := wrong.AddArticles(ctx, []source.Address{addr}, fixtureTime); !errors.Is(err, ErrBinding) {
		t.Fatal("замена бакета после Open", err)
	}
	if _, err := conn.Exec(ctx, `UPDATE library_meta SET schema_version=schema_version+1`); err != nil {
		t.Fatal(err)
	}
	if _, err := l.AddArticles(ctx, []source.Address{addr}, fixtureTime); !errors.Is(err, ErrBinding) {
		t.Fatal("смена версии", err)
	}
	if _, err := conn.Exec(ctx, `UPDATE library_meta SET schema_version=$1`, SchemaVersion); err != nil {
		t.Fatal(err)
	}
	testSequence(t, ctx, l, second, addr)
	testPublication(t, ctx, l, second, addr.ArticleID())
	testOutbox(t, ctx, l, second)
	testHTTP(t, ctx, l, second)
	testImages(t, ctx, l, second)
	testDownload(t, ctx, l, second)
	testInventory(t, ctx, l)
	testReader(t, ctx, l, second)
	testWebSearch(t, ctx, l, second)
	testInboxReader(t, ctx, l)
	testQueue(t, ctx, l, second)
	testImageJob(t, ctx, l, second)
	testChangedPage(t, ctx, l, second)
	testBatches(t, ctx, l, second)
	testRetryBatch(t, ctx, l, second)
	testWork(t, ctx, l, second)
	testFeeds(t, ctx, l, second)
	testIntake(t, ctx, l, second)
	testFeedRaces(t, ctx, l, second)
	checkFeedHistory(t, ctx, l)
	testStatus(t, ctx, l)
	testExports(t, ctx, l)
	testSchedule(t, ctx, l, second)
	if _, err := Open(ctx, conn, unavailableBucket{bucket}); !errors.Is(err, ErrBucket) {
		t.Fatal("недоступность RustFS", err)
	}
	if err := second.sliceConn().Close(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(ctx, second.sliceConn(), bucket); !errors.Is(err, ErrDatabase) {
		t.Fatal("недоступность PostgreSQL", err)
	}
}

func testPublication(t *testing.T, ctx context.Context, l, second *Library, id source.ArticleID) {
	t.Helper()
	assertState := func(current int64, jobs, versions int) {
		t.Helper()
		var ok bool
		err := l.conn.QueryRow(ctx, `SELECT coalesce(current_snapshot_id,0)=$2 AND revision=$4
			AND (SELECT count(*) FROM jobs)=$3 AND (SELECT count(*) FROM snapshots)=$4
			AND (SELECT count(*) FROM artifacts)=2*$4 AND (SELECT count(*) FROM outbox)=$4 FROM articles WHERE id=$1`, id, current, jobs, versions).Scan(&ok)
		if err != nil || !ok {
			t.Fatalf("current=%d jobs=%d versions=%d: %v", current, jobs, versions, err)
		}
	}
	assertState(0, 0, 0)
	raw := []byte(`<article data-article-id="42"><h1>HTTP</h1><div id="post-content-body"><h2>Проверка</h2><p>Свежесть данных CI/CD C++ 429</p></div></article>`)
	job, err := l.PrepareManual(ctx, id, 0, raw)
	if err != nil {
		t.Fatal(err)
	}
	assertState(0, 1, 0)
	wrong := job
	wrong.Token = "stale"
	if _, err := second.Publish(ctx, wrong); !errors.Is(err, store.ErrLease) {
		t.Fatal("чужая аренда", err)
	}
	if _, err := l.conn.Exec(ctx, `ALTER TABLE outbox ADD CONSTRAINT force_failure CHECK(false)`); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Publish(ctx, job); err == nil {
		t.Fatal("ожидался откат при отказе outbox")
	}
	assertState(0, 1, 0)
	if _, err := l.conn.Exec(ctx, `ALTER TABLE outbox DROP CONSTRAINT force_failure`); err != nil {
		t.Fatal(err)
	}
	// Both clients retry the same operation after the failed commit.
	type outcome struct {
		snapshot int64
		err      error
	}
	outcomes := make(chan outcome, 2)
	for _, client := range []*Library{l, second} {
		go func() { version, err := client.Publish(ctx, job); outcomes <- outcome{version, err} }()
	}
	a, b := <-outcomes, <-outcomes
	first := a.snapshot
	if a.err != nil || b.err != nil || first == 0 || first != b.snapshot {
		t.Fatal(a, b)
	}
	if replay, err := l.Publish(ctx, job); err != nil || replay != first {
		t.Fatal("повтор", replay, err)
	}
	assertState(first, 1, 1)
	if _, err := l.PrepareManual(ctx, id, 0, raw); !errors.Is(err, store.ErrConflict) {
		t.Fatal("устаревший снимок", err)
	}
	assertState(first, 1, 1)
	const query = `HTTP "свежесть данных" CI/CD 429`
	if _, ok, err := l.FindFirst(ctx, query); err != nil || ok {
		t.Fatal("преждевременная выдача", err)
	}
	if _, err := l.conn.Exec(ctx, `ALTER TABLE outbox ADD CONSTRAINT force_ack_failure CHECK(delivered_at IS NULL)`); err != nil {
		t.Fatal(err)
	}
	if ok, err := l.IndexNext(ctx); err == nil || ok {
		t.Fatal("ожидался откат при отказе подтверждения")
	}
	if _, ok, err := l.FindFirst(ctx, query); err != nil || ok {
		t.Fatal("индекс изменился без подтверждения", err)
	}
	if _, err := l.conn.Exec(ctx, `ALTER TABLE outbox DROP CONSTRAINT force_ack_failure`); err != nil {
		t.Fatal(err)
	}
	makeRetryDue(t, ctx, l, id)
	if ok, err := l.IndexNext(ctx); err != nil || !ok {
		t.Fatal("индексация", err)
	}
	if ok, err := second.IndexNext(ctx); err != nil || ok {
		t.Fatal("повтор доставки", err)
	}
	checkHit := func(q string, want int64) {
		t.Helper()
		hit, ok, err := l.FindFirst(ctx, q)
		if err != nil || !ok || hit.ID != id || hit.SnapshotID != want || hit.BlockNo == 0 || len(hit.Excerpt) == 0 {
			t.Fatalf("%q: %+v, %v", q, hit, err)
		}
	}
	checkHit(query, first)
	broken := *l
	broken.objects = brokenReads{l.objects}
	if _, ok, err := broken.FindFirst(ctx, `C#`); err != nil || ok {
		t.Fatal("ложный кандидат не требует чтения S3", err)
	}
	if _, ok, err := broken.FindFirst(ctx, query); err == nil || ok {
		t.Fatal("цитата без проверки исходного объекта", err)
	}
	newHTML := []byte(strings.Replace(string(raw), "Свежесть данных CI/CD C++ 429", "Последняя редакция", 1))
	interrupted := *l
	interrupted.objects = interruptedUpload{l.objects}
	next, err := interrupted.PrepareManual(ctx, id, first, newHTML)
	if !errors.Is(err, io.ErrClosedPipe) || next.Operation == "" {
		t.Fatal("ожидался обрыв до второго PUT", err)
	}
	if _, err := l.Publish(ctx, next); err == nil {
		t.Fatal("неполная пара опубликована")
	}
	if err := l.RetryManual(ctx, next, raw); !errors.Is(err, store.ErrConflict) {
		t.Fatal("посторонний файл при повторе", err)
	}
	if err := l.RetryManual(ctx, next, nil); err != nil {
		t.Fatal("повтор из HTML после обрыва", err)
	}
	if _, err := broken.Publish(ctx, next); err == nil {
		t.Fatal("публикация без сверки")
	}
	assertState(first, 2, 1)
	checkHit(query, first)
	if _, err := l.conn.Exec(ctx, `UPDATE jobs SET lease_until=clock_timestamp() WHERE operation_id=$1`, next.Operation); err != nil {
		t.Fatal(err)
	}
	taken, err := second.Reclaim(ctx, next.Operation)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.Publish(ctx, next); !errors.Is(err, store.ErrLease) {
		t.Fatal("отозванная аренда", err)
	}
	var last int64
	racing := *l
	racing.objects = duringRead{l.objects, func() {
		var err error
		last, err = second.Publish(ctx, taken)
		if err != nil {
			t.Fatal(err)
		}
	}}
	if _, ok, err := racing.FindFirst(ctx, query); ok || !errors.Is(err, store.ErrConflict) {
		t.Fatal("редакция изменилась во время чтения", err)
	}
	assertState(last, 2, 2)
	if _, ok, err := l.FindFirst(ctx, query); err != nil || ok {
		t.Fatal("устаревшая цитата", err)
	}
	if ok, err := broken.IndexNext(ctx); err == nil || ok {
		t.Fatal("подтверждено при сбое S3")
	}
	makeRetryDue(t, ctx, l, id)
	if ok, err := l.IndexNext(ctx); err != nil || !ok {
		t.Fatal(err)
	}
	checkHit("редакция", last)
	if _, err := l.conn.Exec(ctx, `UPDATE outbox SET delivered_at=NULL WHERE revision=1`); err != nil {
		t.Fatal(err)
	}
	if _, err := second.IndexNext(ctx); err != nil {
		t.Fatal(err)
	}
	checkHit("последняя", last)
	for version, want := range map[int64][]byte{first: raw, last: newHTML} {
		got, err := l.ReadSnapshot(ctx, id, version, "html")
		if err != nil || !bytes.Equal(got, want) {
			t.Fatal("потеря истории", version, err)
		}
	}
}

type duringRead struct {
	Objects
	onRead func()
}

func (b duringRead) Open(ctx context.Context, key string) (io.ReadCloser, error) {
	if key != markerKey {
		b.onRead()
	}
	return b.Objects.Open(ctx, key)
}

type unavailableBucket struct{ Objects }

func (unavailableBucket) Open(context.Context, string) (io.ReadCloser, error) {
	return nil, io.ErrClosedPipe
}

type interruptedUpload struct{ Objects }

func (b interruptedUpload) PutIfAbsent(ctx context.Context, key string, data []byte) error {
	if strings.HasSuffix(key, ".md") {
		return io.ErrClosedPipe
	}
	if err := b.Objects.PutIfAbsent(ctx, key, data); err != nil {
		return err
	}
	return io.ErrUnexpectedEOF // ответ потерялся уже после записи HTML
}

type brokenReads struct{ Objects }

func (b brokenReads) Open(ctx context.Context, key string) (io.ReadCloser, error) {
	if key == markerKey {
		return b.Objects.Open(ctx, key)
	}
	return nil, io.ErrUnexpectedEOF
}

// Prove the second session waited for this transaction instead of relying on a delay.
func duringAddition(t *testing.T, ctx context.Context, first, second *Library, addr source.Address, rollback bool, action func() error) {
	t.Helper()
	pid := int32(second.sliceConn().PgConn().PID())
	done := make(chan error, 1)
	err := first.write(ctx, func(tx pgx.Tx) error {
		added, err := first.addArticle(ctx, tx, addr, "manual", source.Metadata{}, fixtureTime)
		if err != nil || !added.Inserted {
			t.Fatal(added, err)
		}
		go func() { done <- action() }()
		for {
			var blocked bool
			if err := tx.QueryRow(ctx, `SELECT pg_backend_pid()=ANY(pg_blocking_pids($1))`, pid).Scan(&blocked); err != nil {
				return err
			}
			if blocked {
				break
			}
			select {
			case err := <-done:
				t.Fatalf("граница не ждала завершения добавления: %v", err)
			default:
			}
		}
		if rollback {
			return pgx.ErrTxClosed
		}
		return nil
	})
	if rollback && !errors.Is(err, pgx.ErrTxClosed) || !rollback && err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func testSequence(t *testing.T, ctx context.Context, first, second *Library, addr source.Address) {
	t.Helper()
	for _, rollback := range []bool{true, false} {
		var seen int64
		duringAddition(t, ctx, first, second, addr, rollback, func() error {
			var err error
			seen, err = second.Boundary(ctx)
			return err
		})
		if rollback && seen != 0 || !rollback && seen != 1 {
			t.Fatal("граница", seen)
		}
	}
	a, _ := source.Resolve("https://habr.com/ru/articles/43/")
	b, _ := source.Resolve("https://habr.com/ru/articles/44/")
	results := make(chan []store.ArticleAddition, 2)
	for l, batch := range map[*Library][]source.Address{first: {a, b, addr}, second: {b, a, addr}} {
		go func() {
			added, err := l.AddArticles(ctx, batch, fixtureTime)
			if err != nil || len(added) != 3 || added[0].ID != batch[0].ArticleID() || added[1].ID != batch[1].ArticleID() || added[2] != (store.ArticleAddition{ID: addr.ArticleID()}) {
				t.Error("порядок результатов добавления", added, err)
			}
			results <- added
		}()
	}
	x, y := <-results, <-results
	if len(x) != 3 || len(y) != 3 || x[0].Inserted != x[1].Inserted || y[0].Inserted != y[1].Inserted || x[0].Inserted == y[0].Inserted {
		t.Fatal("обе новые статьи должен добавить один клиент", x, y)
	}
	if _, err := first.conn.Exec(ctx, `UPDATE public.articles SET url=$1 WHERE id=$2`, b.URL, a.ArticleID()); err != nil {
		t.Fatal(err)
	}
	c, _ := source.Resolve("https://habr.com/ru/articles/45/")
	if added, err := first.AddArticles(ctx, []source.Address{c, a}, fixtureTime); !errors.Is(err, store.ErrConflict) || added != nil {
		t.Fatal("подмена адреса во второй статье пакета", added, err)
	}
	if n, err := second.Boundary(ctx); err != nil || n != 3 {
		t.Fatal("после отката изменилась граница", n, err)
	}
	if _, err := first.conn.Exec(ctx, `UPDATE public.articles SET url=$1 WHERE id=$2`, a.URL, a.ArticleID()); err != nil {
		t.Fatal(err)
	}
}
