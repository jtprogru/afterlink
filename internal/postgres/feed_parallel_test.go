//go:build slice

package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jtprogru/afterlink/internal/feeds"
	"github.com/jtprogru/afterlink/internal/httpclient"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
	"github.com/jtprogru/afterlink/internal/web"
)

// Отдельная пустая пара PostgreSQL и RustFS, без данных TestSlice.
func TestFeedParallel(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	var wg sync.WaitGroup
	defer wg.Wait()
	defer cancel()
	conn := connectSlice(t, ctx)
	bucket := sliceBucket(t, "afterlink-slice")
	if err := Init(ctx, conn, bucket); err != nil {
		t.Fatal(err)
	}
	l, err := Open(ctx, conn, bucket)
	if err != nil {
		t.Fatal(err)
	}
	var pids []int32
	session := func() *Library {
		t.Helper()
		s, err := l.Session(ctx, connectSlice(t, ctx))
		if err != nil {
			t.Fatal(err)
		}
		pids = append(pids, int32(s.sliceConn().PgConn().PID()))
		return s
	}
	const article = "https://habr.com/ru/articles/42/"
	const alias = "https://habr.com/ru/companies/example/articles/42/?from=feed"
	a, err := source.Resolve(article)
	if err != nil {
		t.Fatal(err)
	}
	item := func(key, link string) string {
		return `<item><guid>` + key + `</guid><link>` + link + `</link></item>`
	}
	now := time.UnixMilli(fixtureTime)
	ready, release := make(chan struct{}, 2), make(chan struct{})
	pollers := [2]*Library{session(), session()}
	urls := [2]string{"https://first.example/rss", "https://second.example/rss"}
	var ids [2]int64
	poll := func(i int, items string, parallel bool) error {
		gets := 0
		client := &httpclient.Client{Now: func() time.Time { return now }, Policy: httpclient.DefaultPolicy(), Transport: sliceTransport(func(r *http.Request) (*http.Response, error) {
			gets++
			if gets != 1 || r.Method != "GET" || r.URL.String() != urls[i] || pollers[i].sliceConn().PgConn().TxStatus() != 'I' {
				return nil, errors.New("неожиданный GET или открытая транзакция")
			}
			if parallel {
				ready <- struct{}{}
				select {
				case <-release:
				case <-r.Context().Done():
					return nil, r.Context().Err()
				}
			}
			xml := `<rss version="2.0"><channel>` + items + `</channel></rss>`
			return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/rss+xml"}}, Body: io.NopCloser(strings.NewReader(xml))}, nil
		})}
		_, err := feeds.PollOne(ctx, pollers[i], client, ids[i], 0)
		if gets != 1 {
			return fmt.Errorf("лента %d: GET=%d, ошибка=%v", ids[i], gets, err)
		}
		return err
	}
	for i, raw := range urls {
		id, added, err := l.AddFeed(ctx, "Подборка", raw, 5)
		if err != nil || !added {
			t.Fatal("подписка", err)
		}
		ids[i] = id
		if err := l.ControlFeed(ctx, id, 1, "enable", fixtureTime); err != nil {
			t.Fatal(err)
		}
		if err := poll(i, "", false); err != nil {
			t.Fatal("пустой первый выпуск", err)
		}
	}
	// Отказ при первой связи после вставки находки должен откатить весь выпуск.
	now = now.Add(6 * time.Minute)
	if _, err := conn.Exec(ctx, `ALTER TABLE discovery_origins ADD CONSTRAINT force_origin_failure CHECK(false)`); err != nil {
		t.Fatal(err)
	}
	var failure *pgconn.PgError
	if err := poll(0, item("seed", article), false); !errors.As(err, &failure) || failure.ConstraintName != "force_origin_failure" {
		t.Fatal("ожидался отказ вставки происхождения", err)
	}
	if _, err := conn.Exec(ctx, `ALTER TABLE discovery_origins DROP CONSTRAINT force_origin_failure`); err != nil {
		t.Fatal(err)
	}
	var ok bool
	err = conn.QueryRow(ctx, `SELECT NOT EXISTS(SELECT FROM feed_seen) AND NOT EXISTS(SELECT FROM feed_keys)
		AND NOT EXISTS(SELECT FROM discoveries) AND NOT EXISTS(SELECT FROM discovery_origins)
		AND last_success_at=$2 AND lease_token IS NULL FROM feeds WHERE feed_id=$1`, ids[0], fixtureTime).Scan(&ok)
	if err != nil || !ok {
		t.Fatal("частичная запись выпуска", err)
	}
	now = now.Add(6 * time.Minute)
	if err := poll(0, item("seed", article), false); err != nil {
		t.Fatal(err)
	}
	var discovery int64
	err = conn.QueryRow(ctx, `SELECT discovery_id FROM discoveries WHERE identity=$1 AND decision='new'
		AND article_id IS NULL AND NOT EXISTS(SELECT FROM articles)`, store.ArticleIdentity(a)).Scan(&discovery)
	if err != nil {
		t.Fatal("до гонки ожидалась новая находка без статьи", err)
	}

	post := func(path string, fields url.Values, target string) func() {
		t.Helper()
		const host = "127.0.0.1:31234"
		const remote = "127.0.0.1:33333"
		s := session()
		h, err := web.NewIntake(s, s, host)
		if err != nil {
			t.Fatal(err)
		}
		kind, body := "text/uri-list", alias+"\n"+article
		var cookies []*http.Cookie
		if fields != nil {
			r := httptest.NewRequestWithContext(ctx, "GET", "http://"+host+"/", nil)
			r.RemoteAddr = remote
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			csrf := regexp.MustCompile(`name="csrf" value="([a-f0-9]+)"`).FindStringSubmatch(w.Body.String())
			if w.Code != 200 || csrf == nil {
				t.Fatal("нет сессии формы", w.Code)
			}
			cookies = w.Result().Cookies()
			fields.Set("csrf", csrf[1])
			kind, body = "application/x-www-form-urlencoded", fields.Encode()
		}
		r := httptest.NewRequestWithContext(ctx, "POST", "http://"+host+path, strings.NewReader(body))
		r.RemoteAddr = remote
		r.Header.Set("Content-Type", kind)
		for _, c := range cookies {
			r.AddCookie(c)
		}
		return func() {
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if fields != nil {
				if w.Code != 303 || w.Header().Get("Location") != target {
					t.Errorf("%s: HTTP %d, переход %q", path, w.Code, w.Header().Get("Location"))
					cancel()
				}
				return
			}
			var report struct {
				Added, Existing int
				Results         []struct{ ID source.ArticleID }
			}
			if err := json.Unmarshal(w.Body.Bytes(), &report); err != nil || w.Code != 200 ||
				report.Added > 1 || report.Added+report.Existing != 2 || len(report.Results) != 2 ||
				report.Results[0].ID != a.ArticleID() || report.Results[1].ID != a.ArticleID() {
				t.Errorf("пакетный API: HTTP %d, %+v, %v", w.Code, report, err)
				cancel()
			}
		}
	}
	form := post("/articles", url.Values{"url": {article}}, "/articles/"+string(a.ArticleID()))
	api := post("/api/v1/articles", nil, "")
	save := post(fmt.Sprintf("/inbox/%d/save", discovery), url.Values{"decision": {"new"}, "return": {"/inbox"}}, "/inbox")
	now = now.Add(6 * time.Minute)
	for i, body := range []string{item("changed", alias), item("other", article)} {
		wg.Go(func() {
			if err := poll(i, body, true); err != nil {
				t.Errorf("лента %d: %v", ids[i], err)
				cancel()
			}
		})
	}
	// После допуска обоих GET ждём, пока все пять сессий встанут в очередь за блокировкой библиотеки.
	for range pollers {
		select {
		case <-ready:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	err = l.write(ctx, func(tx pgx.Tx) error {
		close(release)
		wg.Go(form)
		wg.Go(api)
		wg.Go(save)
		for {
			var waiting bool
			err := tx.QueryRow(ctx, `SELECT bool_and(cardinality(pg_blocking_pids(pid))>0) FROM unnest($1::int[]) AS p(pid)`, pids).Scan(&waiting)
			if err != nil || waiting {
				return err
			}
		}
	})
	if err != nil {
		t.Fatal("барьер записи", err)
	}
	wg.Wait()
	// Если статья уже добавлена формой или API, save не меняет ни способ добавления, ни решение.
	err = conn.QueryRow(ctx, `SELECT (SELECT count(*) FROM articles)=1 AND (SELECT count(*) FROM discoveries)=1
		AND a.seq=1 AND (a.origin,d.decision) IN (('inbox','saved'),('manual','new'))
		AND (SELECT count(*) FROM discovery_origins WHERE discovery_id=d.discovery_id AND last_seen_at=$4)=2
		AND (SELECT count(*) FROM feed_seen)=2 AND (SELECT count(*) FROM feed_keys)=3
		AND NOT EXISTS(SELECT FROM jobs)
		FROM articles a JOIN discoveries d ON d.article_id=a.id
		WHERE a.id=$1 AND d.identity=$2 AND d.discovery_id=$3`, a.ArticleID(), store.ArticleIdentity(a), discovery, now.UnixMilli()).Scan(&ok)
	if err != nil || !ok {
		t.Fatal("ожидались одна статья, seq=1, прежняя находка, два происхождения и ноль заданий", err)
	}

	// Одинаковые GUID разных лент и одинаковые заголовки не объединяют разные статьи.
	now = now.Add(6 * time.Minute)
	for i, key := range []string{"81621", "81622"} {
		entry := item("shared", "https://habr.com/ru/articles/"+key+"/")
		if err := poll(i, strings.Replace(entry, "<item>", "<item><title>Новости</title>", 1), false); err != nil {
			t.Fatal(err)
		}
	}
	var skipped int64
	if err := conn.QueryRow(ctx, `SELECT discovery_id FROM discoveries WHERE title='Новости' AND url LIKE '%/81621/'`).Scan(&skipped); err != nil {
		t.Fatal(err)
	}
	if err := l.DecideDiscovery(ctx, skipped, "new", "skip", now.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if err := l.ControlFeed(ctx, ids[0], 3, "retire", now.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if err := l.RestoreFeed(ctx, ids[0], 4, urls[0]); err != nil {
		t.Fatal(err)
	}
	if err := l.ControlFeed(ctx, ids[0], 5, "enable", now.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{"", item("reappeared", "https://habr.com/ru/articles/81621/")} {
		now = now.Add(6 * time.Minute)
		if err := poll(0, body, false); err != nil {
			t.Fatal(err)
		}
	}
	err = conn.QueryRow(ctx, `SELECT (SELECT count(*) FROM discoveries)=3 AND (SELECT count(*) FROM discoveries WHERE title='Новости')=2
		AND decision='skipped' AND last_seen_at=$2 AND NOT EXISTS(SELECT FROM jobs) FROM discoveries WHERE discovery_id=$1`, skipped, now.UnixMilli()).Scan(&ok)
	if err != nil || !ok {
		t.Fatal("повторная доставка после восстановления подписки", err)
	}
}
