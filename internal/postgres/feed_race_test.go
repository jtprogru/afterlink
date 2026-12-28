//go:build slice

package postgres

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jtprogru/afterlink/internal/feeds"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

func testFeedRaces(t *testing.T, ctx context.Context, l, second *Library) {
	t.Helper()
	now := fixtureTime + 86400000
	clock := func() time.Time { return time.UnixMilli(now) }
	issue := func(ids ...int) store.FeedIssue {
		i := store.FeedIssue{Format: "RSS", Read: len(ids)}
		for _, id := range ids {
			a, _ := source.Resolve(fmt.Sprintf("https://habr.com/ru/articles/%d/", id))
			identity := store.ArticleIdentity(a)
			i.Candidates = append(i.Candidates, store.FeedCandidate{Address: a, Identity: identity, Digest: feeds.Digest(identity), Key: fmt.Sprintf("guid:%d", id), URL: a.URL, Meta: source.Metadata{Title: fmt.Sprintf("Из выпуска %d", id)}})
		}
		return i
	}
	claim := func(id int64) store.FeedLease {
		t.Helper()
		now += 300000
		f, err := second.ClaimFeed(ctx, id, 0, clock, time.Minute, 3)
		if err != nil || f.Token == "" {
			t.Fatal("аренда выпуска", err)
		}
		if until, err := second.FeedGate(f).Reserve(ctx, []string{f.Host}, func() int64 { return now }, 5000); err != nil || until != 0 {
			t.Fatal("допуск", until, err)
		}
		return f
	}
	newFeed := func(i int, baseline store.FeedIssue) int64 {
		t.Helper()
		name := "Издания, технологии"
		if i == 3 {
			name = "Лента с длинным именем " + strings.Repeat("новости", 26)
		}
		id, ok, err := l.AddFeed(ctx, name, fmt.Sprintf("https://origin.example/feeds/%d", i), 5)
		if err != nil || !ok {
			t.Fatal(err)
		}
		if err := l.ControlFeed(ctx, id, 1, "enable", now); err != nil {
			t.Fatal(err)
		}
		if _, _, err := second.AcceptFeed(ctx, claim(id), clock, baseline); err != nil {
			t.Fatal(err)
		}
		return id
	}
	first := newFeed(1, issue(99502, 99503))
	publication := issue(99504, 75129, 99505)
	f := claim(first)
	// Первый сеанс уже вставил статью, но ещё не закоммитил её. Опрос не должен оставить сироту.
	duringAddition(t, ctx, l, second, publication.Candidates[0].Address, false, func() error {
		_, _, err := second.AcceptFeed(ctx, f, clock, publication)
		return err
	})
	var discovery int64
	if err := l.conn.QueryRow(ctx, `SELECT discovery_id FROM discoveries WHERE identity=$1`, publication.Candidates[2].Identity).Scan(&discovery); err != nil {
		t.Fatal(err)
	}
	duringAddition(t, ctx, l, second, publication.Candidates[2].Address, true, func() error {
		return second.DecideDiscovery(ctx, discovery, "new", "save", now)
	})
	// Одна и та же публикация уже доставлена до начальной границы трёх других лент.
	for i := 2; i <= 4; i++ {
		id := newFeed(i, issue(75129))
		if err := l.ControlFeed(ctx, id, 3, "retire", now); err != nil {
			t.Fatal(err)
		}
	}
	f = claim(first)
	calls := 0
	_, _, err := l.AcceptFeed(ctx, f, func() time.Time {
		calls++
		if calls == 1 {
			return clock()
		}
		return time.UnixMilli(f.Until)
	}, issue(99509))
	if !errors.Is(err, store.ErrLease) {
		t.Fatal("истёкшая перед commit аренда", err)
	}
	if err := l.ReleaseFeed(ctx, f); err != nil {
		t.Fatal(err)
	}
	f = claim(first)
	if _, err := second.FailFeed(ctx, f, clock, "HTTP 503", false, now+600000, 2); err != nil {
		t.Fatal(err)
	}
}

func checkFeedHistory(t *testing.T, ctx context.Context, l *Library) {
	t.Helper()
	var ok bool
	err := l.conn.QueryRow(ctx, `SELECT (SELECT count(*) FROM discoveries)=7
		AND (SELECT count(*) FROM discovery_origins)=15
		AND NOT EXISTS(SELECT FROM feed_keys WHERE item_key_digest=$1)
		AND EXISTS(SELECT FROM feed_keys WHERE item_key_digest=$2)
		AND EXISTS(SELECT FROM public.direct_feeds WHERE url_digest=$3 AND blocked_reason IS NOT NULL AND etag='"safe"' AND baseline_at IS NOT NULL)
		AND EXISTS(SELECT FROM public.direct_feeds WHERE host='origin.example' AND attempts=2 AND retry_at=last_attempt_at+600000 AND state='active')
		AND (SELECT count(*) FROM public.direct_feeds WHERE host='origin.example' AND state='retired' AND url IS NULL)=3`, feeds.Digest("guid:99509"), feeds.Digest("guid:id-private-995-test"), feeds.Digest("https://delivery.example/rss?token=private-995-test")).Scan(&ok)
	if err != nil || !ok {
		t.Fatal("наблюдения, граница, отписка или срок после отказа", err)
	}
	for _, tc := range []struct {
		id               int
		decision, origin string
		links            int
	}{{99502, "skipped", "manual", 3}, {99503, "saved", "inbox", 3}, {99504, "new", "manual", 1}, {99505, "saved", "inbox", 1}, {75129, "new", "manual", 4}} {
		a, _ := source.Resolve(fmt.Sprintf("https://habr.com/ru/articles/%d/", tc.id))
		var decision string
		err := l.conn.QueryRow(ctx, `SELECT decision FROM discoveries WHERE identity=$1 AND article_id=$2`, store.ArticleIdentity(a), a.ArticleID()).Scan(&decision)
		if err != nil || decision != tc.decision {
			t.Fatal("утрачено решение", tc.id, err)
		}
		card, err := l.Card(ctx, a.ArticleID())
		if err != nil || len(card.Subscriptions) != tc.links || card.Origin != tc.origin || tc.id != 75129 && card.Busy {
			t.Fatal("происхождение", tc.id, err)
		}
	}
}
