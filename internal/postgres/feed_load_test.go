//go:build slice

package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jtprogru/afterlink/internal/feeds"
	"github.com/jtprogru/afterlink/internal/httpclient"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

// Запуск после TestSlice на отдельном одноразовом стенде: меняет историю находок.
func TestFeedLoad(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	conn := connectSlice(t, ctx)
	l, err := Open(ctx, conn, sliceBucket(t, "afterlink-slice"))
	if err != nil {
		t.Fatal("не удалось открыть тестовую библиотеку")
	}
	const feed = "https://load.example/rss"
	now := time.UnixMilli(fixtureTime)
	id, added, err := l.AddFeed(ctx, "Нагрузка", feed, 5)
	if err != nil || !added || l.ControlFeed(ctx, id, 1, "enable", now.UnixMilli()) != nil {
		t.Fatal("не удалось включить новую подписку")
	}
	poll := func(items string) {
		t.Helper()
		now = now.Add(5 * time.Minute)
		requests := 0
		client := &httpclient.Client{Now: func() time.Time { return now }, Policy: httpclient.DefaultPolicy(), Transport: sliceTransport(func(r *http.Request) (*http.Response, error) {
			if r.Method != "GET" || r.URL.String() != feed {
				t.Fatal("неожиданный запрос")
			}
			requests++
			xml := `<rss version="2.0"><channel>` + items + `</channel></rss>`
			return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/rss+xml"}}, Body: io.NopCloser(strings.NewReader(xml))}, nil
		})}
		if _, err := feeds.PollOne(ctx, l, client, id, 0); err != nil || requests != 1 {
			t.Fatalf("приём выпуска: GET=%d, ошибка=%T", requests, err)
		}
	}
	poll("") // Пустая начальная граница.
	const link = "https://stories.example/read?story="
	item := func(key string) string { return `<item><link>` + link + key + `</link></item>` }
	poll(item("a#one") + item("b#one") + item("a#two"))
	sub := directSubscriptionID(t, l, id)
	page, err := l.Inbox(ctx, store.InboxFilter{SubscriptionID: sub, State: "new", Sort: "seen", Page: 1})
	missing := map[string]bool{link + "a": true, link + "b": true}
	for _, d := range page.Items {
		if d.Supported {
			delete(missing, d.URL)
		}
	}
	if err != nil || len(page.Items) != 2 || len(missing) != 0 {
		t.Fatal("ожидались две разные общие ссылки с исходным query и без фрагмента")
	}

	const batch, rounds = 500, 5
	issue := func(n int) string {
		var items strings.Builder
		for i := range batch {
			items.WriteString(item(fmt.Sprint(n*batch + i)))
		}
		return items.String()
	}
	type size struct{ rows, data, indexes int64 }
	previous := make(map[string]size)
	measure := func(phase string, want int) {
		t.Helper()
		for _, table := range []string{"feed_seen", "feed_keys"} {
			var s size
			var count int
			err := conn.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE feed_id=$1),
				pg_table_size($2::text::regclass), pg_indexes_size($2::text::regclass) FROM public.`+table, id, "public."+table).Scan(&s.rows, &count, &s.data, &s.indexes)
			if err != nil || count != want {
				t.Fatalf("%s %s: в ленте %d строк, ожидалось %d, ошибка=%T", phase, table, count, want, err)
			}
			p, ok := previous[table]
			if !ok {
				p = s
			}
			t.Logf("%s %s: rows=%d (%+d) table_bytes=%d (%+d) indexes_bytes=%d (%+d)", phase, table, s.rows, s.rows-p.rows, s.data, s.data-p.data, s.indexes, s.indexes-p.indexes)
			previous[table] = s
		}
		var total, latest int
		err := conn.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE last_seen_at=$2) FROM public.discovery_origins WHERE feed_id=$1`, id, now.UnixMilli()).Scan(&total, &latest)
		if err != nil || total != want || latest != batch {
			t.Fatalf("%s: происхождений %d, в последнем выпуске %d, ошибка=%T", phase, total, latest, err)
		}
	}
	same := issue(0)
	poll(same)
	measure("до нагрузки", 2+batch)
	// Для неизменных ключей не должно появляться новых версий строк (MVCC).
	versions := func() []string {
		t.Helper()
		var ids []string
		if err := conn.QueryRow(ctx, `SELECT array_agg(xmin::text ORDER BY item_key_digest) FROM public.feed_keys WHERE feed_id=$1`, id).Scan(&ids); err != nil {
			t.Fatal(err)
		}
		return ids
	}
	before := versions()
	for range rounds {
		poll(same)
	}
	measure(fmt.Sprintf("повтор %d×%d", rounds, batch), 2+batch)
	if !slices.Equal(before, versions()) {
		t.Error("повтор выпуска перезаписал прежние ключи")
	}
	for i := range rounds {
		poll(issue(i + 1))
	}
	measure(fmt.Sprintf("уникальные %d×%d", rounds, batch), 2+batch*(1+rounds))

	if _, err := conn.Exec(ctx, `ANALYZE public.feeds, public.subscriptions, public.subscription_seen, public.feed_seen, public.feed_keys, public.discoveries, public.discovery_origins`); err != nil {
		t.Fatal("не удалось собрать статистику")
	}
	due := now.Add(5 * time.Minute).UnixMilli()
	ids, err := l.DueFeeds(ctx, due)
	if err != nil || !slices.Contains(ids, id) {
		t.Fatal("не наступил срок опроса")
	}
	filter := store.InboxFilter{SubscriptionID: sub, State: "new", Sort: "seen", Page: 1}
	first, err := l.Inbox(ctx, filter)
	if err != nil || len(first.Items) != 20 || !first.More {
		t.Fatal("первая страница находок", err)
	}
	filter.Page++
	second, err := l.Inbox(ctx, filter)
	if err != nil || second.Page != 2 || len(second.Items) != 20 || !second.More || first.Items[19].ID != second.Items[0].ID+1 {
		t.Fatal("граница страниц", err)
	}
	if err := l.SetReaction(ctx, second.Items[0].ID, "none", "dislike"); err != nil {
		t.Fatal(err)
	}
	// EXPLAIN ANALYZE исполняет и изменяющие запросы, поэтому откатываем их вместе.
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal("не удалось начать проверку планов")
	}
	explain := feedLoadExplain(t, ctx, tx)
	d := page.Items[0]
	a, err := source.Resolve(d.URL)
	if err != nil {
		t.Fatal(err)
	}
	digest := feeds.Digest(store.ArticleIdentity(a))
	explain("сроки", "SELECT feed_id FROM public.feeds", len(ids), due)
	explain("обратный поиск", "WITH origins AS (", 1, d.ID, digest, []int64{})
	explain("фильтр происхождений", "SELECT d.discovery_id,d.url", 21, sub, 21, "")
	explain("фильтр по отметке и подписке", "SELECT d.discovery_id,d.url", 1, sub, 21, "dislike")
	explain("дедупликация находки", "SELECT discovery_id,identity,url,article_id FROM public.discoveries", 1, digest, nil)
	explain("повтор наблюдения", "WITH seen AS (", 1, id, digest, due, []int64{})
	explain("повтор ключа", "WITH added_keys AS (", 1, id, digest, []string{feeds.Digest("link:" + digest)})
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal("не удалось откатить проверку планов")
	}
	if err := l.ControlFeed(ctx, id, 3, "retire", due); err != nil {
		t.Fatal(err)
	}
	testFeedRemovalLoad(t, ctx, l, id, 2+batch*(1+rounds))
}

func feedLoadExplain(t *testing.T, ctx context.Context, tx pgx.Tx) func(string, string, int, ...any) {
	return func(name, prefix string, wantRows int, args ...any) {
		t.Helper()
		// Берём ровно один запрос, подготовленный pgx в этом сеансе при штатном вызове.
		var sql string
		err := tx.QueryRow(ctx, `SELECT (SELECT statement FROM pg_prepared_statements WHERE NOT from_sql AND starts_with(statement,$1))`, prefix).Scan(&sql)
		if err != nil {
			t.Fatalf("%s: не найден однозначный запрос pgx", name)
		}
		var plans []struct {
			Plan     feedLoadPlan
			Time     float64 `json:"Execution Time"`
			Triggers []struct {
				Constraint string `json:"Constraint Name"`
				Time       float64
				Calls      int
			}
		}
		var raw []byte
		err = tx.QueryRow(ctx, `EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) `+sql, args...).Scan(&raw)
		if err == nil {
			err = json.Unmarshal(raw, &plans)
		}
		if err != nil || len(plans) != 1 {
			t.Fatalf("%s: ошибка EXPLAIN (%T)", name, err)
		}
		p := plans[0].Plan
		t.Logf("%s: %s; rows=%.0f, %.3f ms, shared hit=%d read=%d", name, strings.Join(p.scans(), ", "), p.Rows, plans[0].Time, p.Hit, p.Read)
		for _, tr := range plans[0].Triggers {
			t.Logf("%s: FK %s, %d проверок, %.3f ms", name, tr.Constraint, tr.Calls, tr.Time)
		}
		if p.Rows != float64(wantRows) {
			t.Fatalf("%s: ожидалось %d строк", name, wantRows)
		}
	}
}

// Не выводим текст плана: условия и параметры могут содержать адреса.
type feedLoadPlan struct {
	Type     string   `json:"Node Type"`
	Relation string   `json:"Relation Name"`
	Index    string   `json:"Index Name"`
	Arbiters []string `json:"Conflict Arbiter Indexes"`
	Loops    float64  `json:"Actual Loops"`
	Rows     float64  `json:"Actual Rows"`
	Hit      int      `json:"Shared Hit Blocks"`
	Read     int      `json:"Shared Read Blocks"`
	Plans    []feedLoadPlan
}

func (p feedLoadPlan) scans() []string {
	if p.Loops == 0 {
		return nil
	}
	var scans []string
	if strings.Contains(p.Type, "Scan") || len(p.Arbiters) != 0 {
		label := p.Type + " " + p.Relation + " " + p.Index + " " + strings.Join(p.Arbiters, ",")
		scans = append(scans, strings.Join(strings.Fields(label), " "))
	}
	for _, child := range p.Plans {
		scans = append(scans, child.scans()...)
	}
	return scans
}

func testFeedRemovalLoad(t *testing.T, ctx context.Context, l *Library, id int64, total int) {
	// Половина находок встречалась в одной из 50 других лент. У каждой ссылки по два ключа.
	const small, perFeed = 50, 30
	var ids []int64
	err := l.conn.QueryRow(ctx, `WITH added AS (
		INSERT INTO feeds(host,url_digest)
		SELECT 'small.example',encode(sha256(convert_to('https://small.example/'||n,'UTF8')),'hex')
		FROM generate_series(1,$1::int) n RETURNING feed_id),
		retired AS (INSERT INTO subscriptions(feed_id,name,state) SELECT feed_id,'Малая','retired' FROM added RETURNING feed_id)
		SELECT array_agg(feed_id ORDER BY feed_id) FROM retired`, small).Scan(&ids)
	if err != nil || len(ids) != small {
		t.Fatal("малые подписки", err)
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := l.conn.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`WITH shared AS (SELECT row_number() OVER (ORDER BY discovery_id) n, identity_digest, d.first_seen_at, d.last_seen_at
		FROM discovery_origins JOIN discoveries d USING(discovery_id) WHERE feed_id=$1 AND reaction IS NULL
		ORDER BY discovery_id LIMIT $2)
		INSERT INTO feed_seen SELECT ($3::bigint[])[1+(n-1)%cardinality($3)],identity_digest,first_seen_at,last_seen_at FROM shared`, id, small*perFeed, ids)
	exec(`INSERT INTO subscription_seen SELECT subscription_id,feed_id,identity_digest
		FROM feed_seen JOIN public.direct_feeds USING(feed_id) WHERE feed_id=ANY($1)`, ids)
	exec(`INSERT INTO discovery_origins(discovery_id,subscription_id,feed_id,first_seen_at,last_seen_at)
		SELECT discovery_id,subscription_id,feed_id,s.first_seen_at,s.last_seen_at
		FROM feed_seen s JOIN subscription_seen USING(feed_id,identity_digest) JOIN discoveries USING(identity_digest) WHERE feed_id=ANY($1)`, ids)
	exec(`INSERT INTO feed_keys SELECT feed_id, encode(sha256(convert_to('guid:'||n||identity_digest,'UTF8')),'hex'), identity_digest
		FROM feed_seen CROSS JOIN LATERAL generate_series(1,CASE WHEN feed_id=$1 THEN 1 ELSE 2 END) n WHERE feed_id=$1 OR feed_id=ANY($2)`, id, ids)
	exec(`ANALYZE public.feeds, public.subscriptions, public.subscription_seen, public.feed_seen, public.feed_keys, public.discoveries, public.discovery_origins`)

	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	start := time.Now()
	p, err := l.PreviewFeedDeletion(ctx, id)
	elapsed := time.Since(start)
	runtime.ReadMemStats(&after)
	if err != nil || p.Total != int64(total) || p.Observations != p.Total || p.Shared != small*perFeed || p.KeptReaction != 1 || p.Removed != p.Total-p.Shared-1 {
		t.Fatal("состав большой подписки", p.Total, p.Observations, p.Shared, p.KeptReaction, p.Removed, err)
	}
	body, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("предпросмотр %d, общих %d: %s, go_alloc_bytes=%d, summary_json_bytes=%d", p.Total, p.Shared, elapsed, after.TotalAlloc-before.TotalAlloc, len(body))
	testFeedRemovalInterrupt(t, ctx, l, p)

	// Пробный прогон даёт реальные запросы pgx и наборы ID для EXPLAIN. Оба прогона откатываем.
	tx, err := l.conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var plan feedDeletionPlan
	if err := plan.calculate(ctx, tx, l.id, id); err != nil {
		t.Fatal(err)
	}
	if err := plan.feedRows(ctx, tx, true); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	tx, err = l.conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	explain := feedLoadExplain(t, ctx, tx)
	const del = "WITH affected AS (DELETE FROM public."
	explain("связи", del+"discovery_origins", total, plan.subscriptionID)
	explain("удаление находок", "DELETE FROM public.discoveries", int(p.Removed), plan.remove)
	explain("последняя связь", "UPDATE public.discoveries SET origin_removed=true", 1, plan.detach)
	explain("наблюдения подписки", del+"subscription_seen", total, plan.subscriptionID)
	explain("подписка", del+"subscriptions", 1, plan.subscriptionID)
	explain("ключи", del+"feed_keys", 2*total, id)
	explain("наблюдения", del+"feed_seen", total, id)
	explain("лента", del+"feeds", 1, id)
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}

	deleter, writer := feedWriter(t, ctx, l), feedWriter(t, ctx, l)
	var deleted, written time.Time
	var result store.FeedDeletion
	runtime.ReadMemStats(&before)
	release, wait := queueFeedWriters(t, ctx, l, deleter, writer, func() error {
		var err error
		result, err = deleter.DeleteFeed(ctx, id, p.Fingerprint)
		deleted = time.Now()
		return err
	}, func() error {
		err := writer.EditFeed(ctx, ids[0], 1, "Малая", 15)
		written = time.Now()
		return err
	}, nil)
	runtime.ReadMemStats(&after)
	if result != p {
		t.Fatal("результат удаления отличается от предпросмотра")
	}
	t.Logf("большая: ожидание library_meta ≥%s, запись=%s, задержка второго писателя=%s, go_alloc_bytes (вся очередь)=%d",
		wait, deleted.Sub(release), written.Sub(release), after.TotalAlloc-before.TotalAlloc)
	var reads, writes time.Duration
	runtime.ReadMemStats(&before)
	for _, smallID := range ids {
		start := time.Now()
		preview, err := l.PreviewFeedDeletion(ctx, smallID)
		reads += time.Since(start)
		if err != nil || preview.Total != perFeed || preview.Removed != perFeed || preview.Observations != perFeed {
			t.Fatal("малая подписка после удаления большой", smallID, err)
		}
		start = time.Now()
		got, err := l.DeleteFeed(ctx, smallID, preview.Fingerprint)
		writes += time.Since(start)
		if err != nil || got != preview {
			t.Fatal("удаление малой подписки", smallID, err)
		}
	}
	runtime.ReadMemStats(&after)
	t.Logf("малые %d×%d: предпросмотры=%s, записи=%s, go_alloc_bytes=%d", small, perFeed, reads, writes, after.TotalAlloc-before.TotalAlloc)
}

func testFeedRemovalInterrupt(t *testing.T, ctx context.Context, l *Library, p store.FeedDeletion) {
	for _, tc := range []struct {
		lock string
		args []any
		want error
	}{
		{`SELECT FROM library_meta WHERE singleton FOR UPDATE`, nil, context.DeadlineExceeded},
		// Блокируем ключ после снятия связей, удаления находок и установки флага, но до COMMIT.
		{`SELECT FROM feed_keys WHERE feed_id=$1 LIMIT 1 FOR UPDATE`, []any{p.ID}, context.Canceled},
	} {
		writer := feedWriter(t, ctx, l)
		attempt, cancel := context.WithTimeout(ctx, 10*time.Second)
		done := make(chan error, 1)
		err := pgx.BeginFunc(ctx, l.conn, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, tc.lock, tc.args...); err != nil {
				return err
			}
			go func() {
				_, err := writer.DeleteFeed(attempt, p.ID, p.Fingerprint)
				done <- err
			}()
			if err := waitFeedWriter(ctx, tx, l, writer); err != nil {
				cancel()
				return errors.Join(err, <-done)
			}
			start := time.Now()
			if tc.want == context.Canceled {
				cancel()
			}
			err := <-done
			t.Logf("прерывание после подтверждённой блокировки: %v за %s", err, time.Since(start))
			if !errors.Is(err, tc.want) {
				return fmt.Errorf("ожидалось %v, получено %v", tc.want, err)
			}
			return nil
		})
		cancel()
		if err != nil {
			t.Fatal(err)
		}
		if tc.want == context.DeadlineExceeded && writer.sliceConn().IsClosed() {
			t.Fatal("ожидание library_meta оборвало соединение")
		}
		// Дождаться отката на сервере и перечитать в другой сессии, включая историю и ревизию.
		if _, err := l.Boundary(ctx); err != nil {
			t.Fatal(err)
		}
		if got, err := l.PreviewFeedDeletion(ctx, p.ID); err != nil || got != p {
			t.Fatal("частичная запись после прерывания", err)
		}
	}
}
