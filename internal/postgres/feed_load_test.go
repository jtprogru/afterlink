//go:build slice

package postgres

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jtprogru/afterlink/internal/feeds"
	"github.com/jtprogru/afterlink/internal/httpclient"
	"github.com/jtprogru/afterlink/internal/store"
)

// Запуск после TestSlice на отдельном одноразовом стенде: меняет историю находок.
func TestFeedLoad(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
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
	page, err := l.Inbox(ctx, store.InboxFilter{SubscriptionID: id, State: "new", Sort: "seen", Page: 1})
	missing := map[string]bool{link + "a": true, link + "b": true}
	for _, d := range page.Items {
		if !d.Supported {
			delete(missing, d.URL)
		}
	}
	if err != nil || len(page.Items) != 2 || len(missing) != 0 {
		t.Fatal("ожидались две разные ссылки без адаптера с исходным query и без фрагмента")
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

	if _, err := conn.Exec(ctx, `ANALYZE public.feeds, public.feed_seen, public.feed_keys, public.discoveries, public.discovery_origins`); err != nil {
		t.Fatal("не удалось собрать статистику")
	}
	due := now.Add(5 * time.Minute).UnixMilli()
	ids, err := l.DueFeeds(ctx, due)
	if err != nil || !slices.Contains(ids, id) {
		t.Fatal("не наступил срок опроса")
	}
	filter := store.InboxFilter{SubscriptionID: id, State: "new", Sort: "seen", Page: 1}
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
	defer func() {
		if err := tx.Rollback(ctx); err != nil {
			t.Error("не удалось откатить проверку планов")
		}
	}()
	explain := func(name, prefix string, wantRows int, args ...any) {
		t.Helper()
		// Берём ровно один запрос, подготовленный pgx в этом сеансе при штатном вызове.
		var sql string
		err := tx.QueryRow(ctx, `SELECT (SELECT statement FROM pg_prepared_statements WHERE NOT from_sql AND starts_with(statement,$1))`, prefix).Scan(&sql)
		if err != nil {
			t.Fatalf("%s: не найден однозначный запрос pgx", name)
		}
		var plans []struct {
			Plan feedLoadPlan
			Time float64 `json:"Execution Time"`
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
		if p.Rows != float64(wantRows) {
			t.Fatalf("%s: ожидалось %d строк", name, wantRows)
		}
	}
	d := page.Items[0]
	digest := feeds.Digest("url:" + d.URL)
	explain("сроки", "SELECT feed_id FROM public.feeds", len(ids), due)
	explain("обратный поиск", "WITH origins AS (", 1, d.ID, digest)
	explain("фильтр происхождений", "SELECT d.discovery_id,d.url", 21, id, 21, "")
	explain("фильтр по отметке и подписке", "SELECT d.discovery_id,d.url", 1, id, 21, "dislike")
	explain("дедупликация находки", "SELECT discovery_id,identity,article_id FROM public.discoveries", 1, digest)
	explain("повтор наблюдения", "INSERT INTO public.feed_seen", 1, id, digest, due)
	explain("повтор ключа", "WITH added_keys AS (", 1, id, digest, []string{feeds.Digest("link:" + digest)})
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
