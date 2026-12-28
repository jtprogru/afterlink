//go:build slice

package postgres

import (
	"errors"
	"strings"
	"testing"

	"github.com/jtprogru/afterlink/internal/feeds"
	"github.com/jtprogru/afterlink/internal/store"
)

func testSectionControls(t *testing.T, l *Library) {
	ctx := t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	conflict := func(err error) {
		t.Helper()
		if !errors.Is(err, store.ErrConflict) {
			t.Fatal("ожидался конфликт", err)
		}
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		_, err := l.conn.Exec(ctx, sql, args...)
		must(err)
	}
	check := func(sql string, args ...any) {
		t.Helper()
		var ok bool
		must(l.conn.QueryRow(ctx, sql, args...).Scan(&ok))
		if !ok {
			t.Fatal(sql)
		}
	}
	rules := func() []store.SourceRule {
		t.Helper()
		r, err := l.SourceRules(ctx)
		must(err)
		return r
	}
	const raw = "https://rss.example/private-marker?lang=ru"
	team := store.SourceInput{Name: "Команда", HomeURL: "https://blog.example/team/", Host: "blog.example", PathPrefix: "/team/"}
	invalid := team
	invalid.FeedURL = "https://rss.example/*"
	if _, err := feeds.CreateSource(ctx, l, invalid, 1); !errors.Is(err, store.ErrInvalid) {
		t.Fatal("маска вместо адреса ленты", err)
	}
	id, err := feeds.CreateSource(ctx, l, team, 1)
	must(err)
	if r := rules(); len(r) != 1 || r[0].ID != id || r[0].Revision != 1 || len(r[0].Subscriptions) != 0 {
		t.Fatal("источник без ленты")
	}
	if !errors.Is(l.AttachFeed(ctx, id, 1, raw+"&token=test", 15), store.ErrInvalid) {
		t.Fatal("персональный адрес в подписке на раздел")
	}
	must(feeds.AttachFeed(ctx, l, id, 1, raw, 15))
	conflict(feeds.AttachFeed(ctx, l, id, 1, raw+"&a=1", 30))
	conflict(feeds.AttachFeed(ctx, l, id, 2, raw, 30))
	first := rules()[0].Subscriptions[0]
	if first.State != "paused" || first.Revision != 1 || first.IntervalMinutes != 15 {
		t.Fatal("новая подписка")
	}
	feed := first.FeedID
	must(l.ChangeSubscription(ctx, first.ID, 1, "enable", 10))
	exec(`UPDATE feeds SET lease_token='old',lease_until=90 WHERE feed_id=$1`, feed)
	ops := team
	ops.Name, ops.PathPrefix, ops.FeedURL = "Эксплуатация", "/ops/", raw
	other, err := feeds.CreateSource(ctx, l, ops, 11)
	must(err)
	check(`SELECT count(*)=1 AND bool_and(lease_token IS NULL AND revision=3 AND next_poll_at=10) FROM feeds`)
	check(`SELECT NOT EXISTS(SELECT FROM direct_feeds)`)
	report, err := l.Status(ctx)
	must(err)
	if !strings.Contains(report, "feeds=2 feeds_paused=1 feeds_priming=1") {
		t.Fatal("общая лента: нет подписок на раздел в статусе", report)
	}
	r := rules()
	if len(r) != 2 || r[0].ID != other || r[1].Revision != 2 || len(r[1].Subscriptions) != 1 {
		t.Fatal("порядок источников или откат подключения")
	}
	second := r[0].Subscriptions[0]
	if second.FeedID != feed || second.ID == first.ID || second.IntervalMinutes != 15 || second.Revision != 3 || !strings.Contains(second.Shared, team.Name) || !strings.Contains(second.Shared, ops.Name) {
		t.Fatal("общая лента")
	}
	conflict(l.ChangeSubscription(ctx, first.ID, 2, "pause", 12))
	conflict(l.ChangeSubscription(ctx, first.ID, 3, "enable", 12))
	must(l.ChangeSubscription(ctx, second.ID, 3, "enable", 12))
	must(feeds.AttachFeed(ctx, l, id, 2, raw+"&a=1", 30))
	check(`SELECT count(*)=2 FROM feeds`)
	// Две подписки получили границу, а третья осталась на паузе.
	exec(`UPDATE subscriptions SET state='active',baseline_at=20 WHERE feed_id=$1`, feed)
	exec(`UPDATE feeds SET lease_token='old',lease_until=90,last_success_at=20,next_poll_at=900020 WHERE feed_id=$1`, feed)
	team.Question = "Какие изменения?"
	conflict(feeds.EditSource(ctx, l, id, 2, team, 30))
	must(feeds.EditSource(ctx, l, id, 3, team, 30))
	check(`SELECT revision=4 AND lease_token='old' FROM feeds WHERE feed_id=$1`, feed)
	team.PathPrefix = "/new/"
	must(feeds.EditSource(ctx, l, id, 4, team, 40))
	check(`SELECT state='priming' AND enabled_at=40 AND baseline_at IS NULL FROM subscriptions WHERE subscription_id=$1`, first.ID)
	check(`SELECT state='active' AND enabled_at=12 AND baseline_at=20 FROM subscriptions WHERE subscription_id=$1`, second.ID)
	check(`SELECT revision=5 AND lease_token IS NULL AND next_poll_at=40 FROM feeds WHERE feed_id=$1`, feed)
	r = rules()
	if r[1].Question != team.Question || r[1].PathPrefix != team.PathPrefix || len(r[1].Subscriptions) != 2 || r[1].Subscriptions[0].ID != first.ID || r[1].Subscriptions[1].State != "paused" {
		t.Fatal("изменение области затронуло другие подписки")
	}
	conflict(l.ChangeSubscription(ctx, r[1].Subscriptions[1].ID, 1, "enable", 41))
	for _, n := range []int{4, 1441} {
		if !errors.Is(l.SetFeedInterval(ctx, feed, 5, n), store.ErrInvalid) {
			t.Fatal("интервал вне диапазона", n)
		}
	}
	conflict(l.SetFeedInterval(ctx, feed, 4, 10))
	must(l.SetFeedInterval(ctx, feed, 5, 10))
	check(`SELECT interval_minutes=10 AND next_poll_at=40 FROM feeds WHERE feed_id=$1`, feed)
	must(l.ChangeSubscription(ctx, first.ID, 6, "pause", 50))
	must(l.SetFeedInterval(ctx, feed, 7, 5))
	check(`SELECT interval_minutes=5 AND next_poll_at=300020 FROM feeds WHERE feed_id=$1`, feed)
	conflict(l.UnblockFeed(ctx, feed, 8))
	exec(`UPDATE feeds SET blocked_reason='HTTP 403',retry_at=200 WHERE feed_id=$1`, feed)
	conflict(l.UnblockFeed(ctx, feed, 7))
	must(l.UnblockFeed(ctx, feed, 8))
	must(l.ChangeSubscription(ctx, first.ID, 9, "enable", 60))
	check(`SELECT blocked_reason IS NULL AND retry_at=200 AND next_poll_at=60 FROM feeds WHERE feed_id=$1`, feed)
	exec(`INSERT INTO http_limits VALUES ('blog.example',100,'rate_limit'),('rss.example',60,'rate_limit'),('other.example',200,'spacing')`)
	limits, err := l.FeedRateLimits(ctx, 60)
	must(err)
	if len(limits) != 1 || limits[team.Host] != 100 {
		t.Fatal("общие ограничения HTTP", limits)
	}
	must(l.ChangeSubscription(ctx, first.ID, 10, "retire", 70))
	if strings.Contains(rules()[1].Subscriptions[0].URL, "private-marker") {
		t.Fatal("в архив попал адрес общей ленты")
	}
	r, err = feeds.SourceRules(ctx, l, 70)
	must(err)
	if r[1].Subscriptions[0].URL != "rss.example" || r[0].Subscriptions[0].RateLimitedUntil != 100 || strings.Contains(r[0].Subscriptions[0].Shared, team.Name) {
		t.Fatal("архив или общая пауза")
	}
	check(`SELECT url=$2 FROM feeds WHERE feed_id=$1`, feed, raw)
	must(l.ChangeSubscription(ctx, second.ID, 11, "retire", 71))
	check(`SELECT url IS NULL FROM feeds WHERE feed_id=$1`, feed)
	must(feeds.AttachFeed(ctx, l, id, 5, raw, 60))
	restored := rules()[1].Subscriptions[0]
	if restored.ID != first.ID || restored.State != "paused" || restored.IntervalMinutes != 5 || restored.Revision != 13 {
		t.Fatal("повторное подключение должно сохранить номер и интервал")
	}
	direct, added, err := l.AddFeed(ctx, "Прямая", raw, 30)
	if err != nil || !added || direct != feed {
		t.Fatal("подключение напрямую", err)
	}
	var directSub int64
	must(l.conn.QueryRow(ctx, `SELECT subscription_id FROM direct_feeds WHERE feed_id=$1`, feed).Scan(&directSub))
	conflict(l.ChangeSubscription(ctx, directSub, 14, "enable", 80))
	must(l.ControlFeed(ctx, feed, 14, "retire", 81))
	check(`SELECT url=$2 FROM feeds WHERE feed_id=$1`, feed, raw)
	must(l.RestoreFeed(ctx, feed, 15, raw))
	must(l.ChangeSubscription(ctx, first.ID, 16, "retire", 82))
	check(`SELECT url=$2 FROM feeds WHERE feed_id=$1`, feed, raw)
	conflict(l.SetFeedInterval(ctx, feed, 17, 60))
	must(l.ControlFeed(ctx, feed, 17, "retire", 83))
	check(`SELECT url IS NULL FROM feeds WHERE feed_id=$1`, feed)

	// Замена прямой подписки не должна отключить раздел на прежнем адресе.
	must(feeds.AttachFeed(ctx, l, id, 6, raw, 30))
	must(l.ChangeSubscription(ctx, first.ID, 19, "enable", 84))
	must(l.RestoreFeed(ctx, feed, 20, raw))
	listed, err := l.Feeds(ctx)
	must(err)
	if len(listed) != 1 || listed[0].LimitedUntil != 100 {
		t.Fatal("в прямой подписке нет паузы хоста активного раздела")
	}
	target, err := l.ReplaceFeed(ctx, feed, 21, raw+"&a=1")
	must(err)
	if target == feed {
		t.Fatal("замена не сменила ленту")
	}
	check(`SELECT f.url=$2 AND d.url IS NULL AND d.state='retired' FROM feeds f JOIN direct_feeds d USING(feed_id) WHERE feed_id=$1`, feed, raw)
	check(`SELECT count(*)=2 AND bool_and(state='paused') FROM subscriptions WHERE feed_id=$1`, target)

	// Два независимых клиента впервые подключают один адрес разными способами.
	peer, err := l.Session(ctx, connectSlice(t, ctx))
	must(err)
	const shared = "https://rss.example/concurrent"
	attached := make(chan error, 1)
	go func() { attached <- feeds.AttachFeed(ctx, peer, id, 7, shared, 30) }()
	number, added, err := l.AddFeed(ctx, "Напрямую", shared, 30)
	must(<-attached)
	must(err)
	if !added {
		t.Fatal("подключение раздела не заменяет прямую подписку")
	}
	check(`SELECT count(*)=2 AND count(source_id)=1 AND bool_and(feed_id=$1 AND url=$2 AND state='paused')
		FROM subscriptions JOIN feeds USING(feed_id) WHERE url=$2`, number, shared)
}
