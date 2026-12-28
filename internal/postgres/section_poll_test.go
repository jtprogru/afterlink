//go:build slice

package postgres

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jtprogru/afterlink/internal/feeds"
	"github.com/jtprogru/afterlink/internal/httpclient"
	"github.com/jtprogru/afterlink/internal/store"
)

func TestSectionControls(t *testing.T) {
	ctx := t.Context()
	conn := connectSlice(t, ctx)
	bucket := sliceBucket(t, "afterlink-slice")
	if err := Init(ctx, conn, bucket); err != nil {
		t.Fatal(err)
	}
	l, err := Open(ctx, conn, bucket)
	if err != nil {
		t.Fatal(err)
	}
	testSectionControls(t, l)
}

func TestSectionPoll(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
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
	second, err := l.Session(ctx, connectSlice(t, ctx))
	if err != nil {
		t.Fatal(err)
	}
	s := &deletionSlice{t, ctx, l, second, fixtureTime}
	const raw = "https://delivery.example/rss"
	attach := func(path string) {
		t.Helper()
		id, err := feeds.CreateSource(ctx, l, store.SourceInput{Name: path, HomeURL: "https://example.org/", Host: "example.org", PathPrefix: path, FeedURL: raw, IntervalMinutes: 5}, s.now)
		s.must(err)
		var sub, revision int64
		s.must(conn.QueryRow(ctx, `SELECT subscription_id,f.revision FROM subscriptions JOIN feeds f USING(feed_id) WHERE source_id=$1`, id).Scan(&sub, &revision))
		s.must(l.ChangeSubscription(ctx, sub, revision, "enable", s.now))
	}
	attach("/team/")
	attach("/ops/")
	f, err := l.ClaimFeed(ctx, 1, 0, s.clock, time.Minute, 3)
	if err != nil || f.Direct || len(f.Scopes) != 2 || !f.NeedsFullIssue() {
		t.Fatal("две границы без прямой подписки", err)
	}
	if g, err := second.ClaimFeed(ctx, 1, 0, s.clock, time.Minute, 3); err != nil || g.Token != "" {
		t.Fatal("повторная аренда общей ленты", err)
	}
	gate := l.FeedGate(f)
	groups := []string{"delivery.example", "example.org"}
	ms := func() int64 { return s.now }
	if _, err := gate.Reserve(ctx, groups[:1], ms, 5000); err == nil {
		t.Fatal("допуск без группы раздела")
	}
	s.must(l.DiscoveryGate("example.org").Extend(ctx, groups[1:], s.now+10000))
	if until, err := gate.Reserve(ctx, groups, ms, 5000); err != nil || until != s.now+10000 {
		t.Fatal("не учтена пауза раздела", until, err)
	}
	s.check(`SELECT attempts=0 AND NOT EXISTS (SELECT FROM http_limits WHERE key='delivery.example') FROM feeds`)
	s.now += 10000
	if until, err := gate.Reserve(ctx, groups, ms, 5000); err != nil || until != 0 {
		t.Fatal("общий допуск", until, err)
	}
	s.must(gate.Extend(ctx, groups, s.now+10000))
	s.check(`SELECT count(*)=2 AND bool_and(until=$1 AND reason='rate_limit') FROM http_limits`, s.now+10000)
	if _, _, err := l.AcceptFeed(ctx, f, s.clock, store.FeedIssue{}); !errors.Is(err, store.ErrInvalid) {
		t.Fatal("304 до границы", err)
	}
	_, err = l.FailFeed(ctx, f, s.clock, "HTTP 429", false, s.now+10000, 1)
	s.must(err)
	s.check(`SELECT bool_and(state='priming' AND baseline_at IS NULL) FROM subscriptions`)
	var body string
	var full bool
	var calls int
	client := &httpclient.Client{Now: s.clock, Policy: httpclient.DefaultPolicy(), Transport: sliceTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		if conn.PgConn().TxStatus() != 'I' || r.URL.String() != raw || (r.Header.Get("If-None-Match") == "") != full {
			t.Fatal("URL, транзакция или условный запрос", calls)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{"Content-Type": {"application/rss+xml"}, "Etag": {`"same"`}}}, nil
	})}
	poll := func(unconditional bool, paths ...string) {
		t.Helper()
		s.now += 360000
		full, body = unconditional, `<rss version="2.0"><channel>`
		for _, path := range paths {
			date := ""
			if strings.HasSuffix(path, "/old") {
				date = `<pubDate>Mon, 01 Jan 2024 00:00:00 GMT</pubDate>`
			}
			body += fmt.Sprintf(`<item><link>https://%s</link>%s</item>`, path, date)
		}
		body += `</channel></rss>`
		before := calls
		if report, err := feeds.PollOne(ctx, l, client, 1, 0); err != nil || calls != before+1 {
			t.Fatal("ожидался один GET", report, err)
		}
	}
	poll(true, "example.org/team/base", "example.org/ops/base")
	s.check(`SELECT count(*)=2 AND bool_and(state='active' AND baseline_at=$1) AND NOT EXISTS (SELECT FROM discoveries)
		AND (SELECT count(*)=2 FROM subscription_seen) FROM subscriptions`, s.now)
	poll(false, "example.org/team/base", "example.org/team/a", "example.org/ops/b", "example.org/team-two/c", "example.org/Team/d", "sub.example.org/team/e")
	s.check(`SELECT count(*)=2 AND bool_and(url='https://example.org'||name||CASE WHEN name='/team/' THEN 'a' ELSE 'b' END)
		AND NOT EXISTS (SELECT FROM articles) AND NOT EXISTS (SELECT FROM jobs)
		FROM discoveries JOIN discovery_origins USING(discovery_id) JOIN subscription_labels USING(subscription_id)`)
	id, inserted, err := l.CreateFeed(ctx, "Общая", raw, 5, &s.now)
	if err != nil || id != 1 || !inserted {
		t.Fatal("подключение прямой подписки", err)
	}
	poll(true, "example.org/team/base", "example.org/team/a", "example.org/other")
	s.check(`SELECT count(*)=4 AND (SELECT count(*)=5 FROM discovery_origins) FROM discoveries`)
	s.check(`SELECT count(*)=1 AND bool_and(source_id IS NULL AND o.first_seen_at=$1) FROM discoveries d
		JOIN discovery_origins o USING(discovery_id) JOIN subscriptions USING(subscription_id) WHERE d.url LIKE '%/base'`, s.now)
	attach("/")
	poll(true, "example.org/team/both")
	s.check(`SELECT count(*)=2 AND bool_and(subscription_id IN (1,3)) FROM discoveries JOIN discovery_origins USING(discovery_id) WHERE url LIKE '%/both'`)
	poll(false, "example.org/team/both", "example.org/team/new")
	s.check(`SELECT count(*)=5 AND count(*) FILTER (WHERE url LIKE '%/new')=3 FROM discoveries JOIN discovery_origins USING(discovery_id) WHERE url LIKE '%/new' OR url LIKE '%/both'`)
	revision := func() int64 {
		var rev int64
		s.must(conn.QueryRow(ctx, `SELECT revision FROM feeds WHERE feed_id=1`).Scan(&rev))
		return rev
	}
	s.must(l.ControlFeed(ctx, id, revision(), "pause", s.now))
	s.must(l.ChangeSubscription(ctx, 1, revision(), "pause", s.now))
	poll(false, "example.org/team/new", "example.org/ops/old", "example.org/ops/next")
	s.check(`SELECT count(*)=2 AND bool_and(subscription_id IN (2,4) AND url LIKE '%/next') FROM discoveries JOIN discovery_origins USING(discovery_id) WHERE url LIKE '%/old' OR url LIKE '%/next'`)
	s.check(`SELECT count(*)=3 AND bool_and((discovery_origins.last_seen_at=$1)=(subscription_id=4)) FROM discovery_origins JOIN discoveries USING(discovery_id) WHERE url LIKE '%/new'`, s.now)
	s.must(l.ChangeSubscription(ctx, 1, revision(), "enable", s.now))
	s.now += 360000
	f, err = l.ClaimFeed(ctx, id, 0, s.clock, time.Minute, 3)
	s.must(err)
	if until, err := l.FeedGate(f).Reserve(ctx, groups, ms, 5000); err != nil || until != 0 {
		t.Fatal("допуск после включения", until, err)
	}
	s.must(feeds.EditSource(ctx, second, 1, 1, store.SourceInput{Name: "Новая область", HomeURL: "https://example.org/", Host: "example.org", PathPrefix: "/new/"}, s.now))
	if _, _, err := l.AcceptFeed(ctx, f, s.clock, store.FeedIssue{Format: "RSS"}); !errors.Is(err, store.ErrLease) {
		t.Fatal("смена области не отозвала аренду", err)
	}
	s.must(l.ChangeSubscription(ctx, 2, revision(), "retire", s.now))
	s.check(`SELECT NOT EXISTS(SELECT FROM articles) AND NOT EXISTS(SELECT FROM jobs)`)
	checkSectionHistory(t, l)
}

func TestSectionRestore(t *testing.T) {
	ctx := t.Context()
	l, err := Open(ctx, connectSlice(t, ctx), sliceBucket(t, "afterlink-slice"))
	if err != nil {
		t.Fatal(err)
	}
	checkSectionHistory(t, l)
}

func checkSectionHistory(t *testing.T, l *Library) {
	t.Helper()
	ctx := t.Context()
	var buf bytes.Buffer
	n, unknown, err := l.ExportFeeds(ctx, &buf, "rss")
	var doc struct {
		Sections []struct {
			ID               int64
			State, URL, Host string
		}
	}
	if err != nil || n != 4 || unknown != 0 || json.Unmarshal(buf.Bytes(), &doc) != nil || len(doc.Sections) != 3 {
		t.Fatal("экспорт общей ленты", n, unknown, err)
	}
	archive := doc.Sections[1]
	if archive.ID != 2 || archive.State != "retired" || archive.URL != "" || archive.Host != "delivery.example" || doc.Sections[0].URL != "https://delivery.example/rss" {
		t.Fatal("адрес активного раздела или отписки")
	}
	for id, count := range map[int64]int{1: 3, 2: 2, 3: 5, 4: 2} {
		page, err := l.Inbox(ctx, store.InboxFilter{State: "all", Sort: "seen", Page: 1, SubscriptionID: id})
		if err != nil || len(page.Items) != count {
			t.Fatal("история подписки", id, len(page.Items), err)
		}
	}
	var ok bool
	err = l.conn.QueryRow(ctx, `SELECT count(*)=4 AND count(*) FILTER (WHERE state='priming' AND baseline_at IS NULL)=1
		AND count(*) FILTER (WHERE state='active' AND baseline_at IS NOT NULL)=1 AND (SELECT count(*)=3 FROM sources)
		AND (SELECT count(*)=7 FROM discoveries) AND (SELECT count(*)=12 FROM discovery_origins)
		AND EXISTS (SELECT FROM subscription_seen LEFT JOIN discoveries USING(identity_digest)
			WHERE discovery_id IS NULL GROUP BY identity_digest HAVING count(*)=2) FROM subscriptions`).Scan(&ok)
	if err != nil || !ok {
		t.Fatal("состояния и история разделов", err)
	}
}
