//go:build slice

package postgres

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jtprogru/afterlink/internal/feeds"
	"github.com/jtprogru/afterlink/internal/httpclient"
	"github.com/jtprogru/afterlink/internal/logging"
	"github.com/jtprogru/afterlink/internal/store"
)

func pollTestDiscoveries(t *testing.T, ctx context.Context, l *Library) error {
	t.Helper()
	const secret = "private-995-test"
	const one = "https://delivery.example/rss?token=" + secret
	const two = "https://delivery.example/atom?hub=go"
	now := time.UnixMilli(fixtureTime)
	add := func(raw string) int64 {
		t.Helper()
		id, inserted, err := l.AddFeed(ctx, "Подборка", raw, 5)
		if err != nil || !inserted {
			t.Fatal("подписка", err)
		}
		if err := l.ControlFeed(ctx, id, 1, "enable", now.UnixMilli()); err != nil {
			t.Fatal(err)
		}
		return id
	}
	a, b := add(one), add(two)
	rss := func(items string) string { return `<rss version="2.0"><channel>` + items + `</channel></rss>` }
	item := func(key, article string) string {
		return `<item><guid>` + key + `</guid><link>https://habr.com/ru/articles/` + article + `/</link><title>Статья ` + article + `</title></item>`
	}
	atom := func(keys ...string) string {
		body := `<feed xmlns="http://www.w3.org/2005/Atom">`
		for _, key := range keys {
			body += `<entry><id>key-` + key + `</id><title>Статья ` + key + `</title><link href="https://habr.com/ru/companies/example/articles/` + key + `/?from=feed"/></entry>`
		}
		return body + `</feed>`
	}
	var url, body string
	var requests int
	client := &httpclient.Client{Now: func() time.Time { return now }, Policy: httpclient.DefaultPolicy(), Transport: sliceTransport(func(r *http.Request) (*http.Response, error) {
		if l.sliceConn().PgConn().TxStatus() != 'I' || r.URL.String() != url || r.Method != "GET" || r.Header.Get("Referer") != "" {
			t.Fatal("лишний GET или транзакция во время GET")
		}
		requests++
		mime := "application/rss+xml"
		if url == two {
			mime = "application/atom+xml"
		}
		status, etag := 200, `"safe"`
		if body == "" {
			status = 304
			if r.Header.Get("If-None-Match") != etag {
				t.Fatal("нет условного запроса")
			}
		}
		if strings.Contains(body, secret) {
			etag = `"` + secret + `"`
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{"Content-Type": {mime}, "Etag": {etag}}}, nil
	})}
	var log bytes.Buffer
	ctx = logging.WithLogger(ctx, slog.New(slog.NewJSONHandler(&log, nil)))
	poll := func(id int64, raw, xml string, want error) map[string]any {
		t.Helper()
		url, body = raw, xml
		now = now.Add(6 * time.Minute)
		before := requests
		log.Reset()
		report, err := feeds.PollOne(ctx, l, client, id, 0)
		if !errors.Is(err, want) || requests != before+1 || strings.Contains(report, secret) {
			t.Fatalf("проверка №%d: %v, GET %d", id, err, requests-before)
		}
		var event map[string]any
		if json.Unmarshal(log.Bytes(), &event) != nil || strings.Contains(log.String(), secret) || event["event"] != "feed.checked" || event["trigger"] != "manual" || event["outside"] != nil || event["baseline"] != nil {
			t.Fatal("событие проверки прямой подписки")
		}
		if want == nil {
			var summary string
			var next int64
			if err := l.conn.QueryRow(ctx, `SELECT summary,next_poll_at FROM feeds WHERE feed_id=$1`, id).Scan(&summary, &next); err != nil {
				t.Fatal(err)
			}
			deadline := time.UnixMilli(next).UTC().Format(time.RFC3339Nano)
			if report != summary+"; срок: "+deadline || event["next_at"] != deadline {
				t.Fatal("результат проверки не совпадает с записью выпуска")
			}
			if before == 0 && summary != "Записей: 2; повторы: 1; неверные: 0; неподдерживаемая база: 0; нет адаптера: 0; старые: 0; новые: 0; в библиотеке: 1; связи: 1" {
				t.Fatal("изменился отчёт первого выпуска")
			}
		}
		return event
	}
	first := poll(a, one, rss(item("base", "99501")+item("alias", "99501")), nil)
	if first["read"] != 2.0 || first["duplicates"] != 1.0 || first["added"] != 0.0 || first["library"] != 1.0 || first["links"] != 1.0 {
		t.Fatal("дубль статьи из библиотеки")
	}
	poll(b, two, atom("99503"), nil)
	var n int
	if err := l.conn.QueryRow(ctx, `SELECT count(*) FROM discoveries`).Scan(&n); err != nil || n != 2 {
		t.Fatal("первые выпуски RSS и Atom должны дать по одной находке", n, err)
	}
	poll(b, two, atom("99501", "99502"), nil)
	f := store.InboxFilter{State: "new", Sort: "seen", Page: 1, Query: "99502", SubscriptionID: directSubscriptionID(t, l, b)}
	p, err := l.Inbox(ctx, f)
	if err != nil || len(p.Items) != 1 {
		t.Fatal("до второй ленты", err)
	}
	id := p.Items[0].ID
	for _, tc := range []struct {
		id       int64
		from, to string
		want     error
	}{
		{id, "none", "like", nil}, {id, "none", "like", nil}, {id, "none", "dislike", store.ErrConflict},
		{id, "like", "dislike", nil}, {id, "dislike", "none", nil}, {id, "dislike", "none", nil},
		{id, "", "like", store.ErrInvalid}, {id, "none", "save", store.ErrInvalid}, {-1, "none", "like", store.ErrInvalid},
		{id + 1000, "none", "like", store.ErrNotFound}, {id, "none", "like", nil},
	} {
		if err := l.SetReaction(ctx, tc.id, tc.from, tc.to); !errors.Is(err, tc.want) {
			t.Fatal(tc, err)
		}
	}
	// Две ленты наблюдают 99501 и 99503 в разном порядке, 99502 встречается в обеих.
	reflected := `<item><link>https://other.example/` + secret + `/</link></item><item><link>https://other.example/</link><title>` + secret + `</title></item>`
	old := strings.Replace(item("old", "99506"), "</item>", "<pubDate>Mon, 01 Jan 2024 00:00:00 GMT</pubDate></item>", 1)
	poll(a, one, rss(item("id-"+secret, "99502")+item("second-id", "99502")+item("third-id", "99503")+item("undated", "99506")+old+reflected), nil)
	f.SubscriptionID, f.Reaction = directSubscriptionID(t, l, a), "like"
	p, err = l.Inbox(ctx, f)
	if err != nil || len(p.Items) != 1 || p.Items[0].ID != id || len(p.Items[0].Feeds) != 2 || p.Items[0].Reaction != "like" {
		t.Fatal("оценка не перенеслась на вторую ленту", err)
	}
	var safe bool
	err = l.conn.QueryRow(ctx, `SELECT etag IS NULL AND (SELECT count(*) FROM discoveries)=4
		AND (SELECT count(*) FROM discovery_origins)=7 AND (SELECT count(*) FROM feed_keys WHERE feed_id=$1)=8
		AND NOT EXISTS(SELECT FROM discoveries WHERE strpos(url||title||author,$2)>0)
		AND NOT EXISTS(SELECT FROM discoveries WHERE url LIKE '%99506%') FROM feeds WHERE feed_id=$1`, a, secret).Scan(&safe)
	if err != nil || !safe {
		t.Fatal("границы, дата дублей, происхождение или отражение персональной ссылки", err)
	}
	poll(a, one, rss(item("fourth-id", "99503")), nil)
	unchanged := poll(a, one, "", nil)
	conflict := poll(a, one, rss(item("transient", "99507")+item("base", "99509")), feeds.ErrPollFailed)
	if unchanged["outcome"] != "not_modified" || unchanged["read"] != nil || conflict["outcome"] != "blocked" || conflict["added"] != nil || conflict["next_at"] != nil {
		t.Fatal("304 или откат конфликта GUID")
	}
	err = l.conn.QueryRow(ctx, `SELECT blocked_reason IS NOT NULL AND etag='"safe"' AND (SELECT count(*) FROM discoveries)=4
		AND (SELECT count(*) FROM discovery_origins)=7 AND NOT EXISTS(SELECT FROM feed_keys WHERE feed_id=$1 AND item_key_digest=$2)
		AND (SELECT count(*) FROM feed_seen WHERE feed_id=$1)=5 FROM feeds WHERE feed_id=$1`, a, feeds.Digest("guid:transient")).Scan(&safe)
	if err != nil || !safe {
		t.Fatal("конфликт GUID не откатил изменения", err)
	}
	p, err = l.Inbox(ctx, store.InboxFilter{State: "new", Sort: "seen", Page: 1})
	if err != nil || len(p.Items) != 3 {
		t.Fatal("отбор новых ссылок", len(p.Items), err)
	}
	for _, d := range p.Items {
		if d.URL == "https://other.example/" {
			if d.Supported || d.Title != "" {
				t.Fatal("разрешено сохранение главной страницы или сохранён персональный маркер")
			}
			if err := l.DecideDiscovery(ctx, d.ID, "new", "save", now.UnixMilli()); !errors.Is(err, store.ErrInvalid) {
				t.Fatal("сохранение без адаптера", err)
			}
		} else if !d.Supported {
			t.Fatal("нет поддержки статьи", d.ID)
		}
	}
	if requests != 7 {
		return fmt.Errorf("неожиданное число GET: %d", requests)
	}
	return nil
}
