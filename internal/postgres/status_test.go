//go:build slice

package postgres

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jtprogru/afterlink/internal/store"
)

func testStatus(t *testing.T, ctx context.Context, l *Library) {
	t.Helper()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := l.conn.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	id, inserted, err := l.AddFeed(ctx, "", "https://rss.medium.com/private-path?token=private-query", 15)
	if err != nil || !inserted {
		t.Fatal("подписка без названия", err)
	}
	defer exec(`DELETE FROM public.feeds WHERE feed_id=$1`, id)
	defer exec(`DELETE FROM public.subscriptions WHERE source_id IS NULL AND feed_id=$1`, id)
	if err := l.ControlFeed(ctx, id, 1, "enable", fixtureTime); err != nil {
		t.Fatal(err)
	}
	lease, err := l.ClaimFeed(ctx, id, 2, func() time.Time { return time.UnixMilli(fixtureTime) }, time.Minute, 3)
	if err != nil || lease.Token == "" {
		t.Fatal("аренда до первой попытки", err)
	}
	const until = fixtureTime + 300000
	exec(`INSERT INTO public.http_limits(key,until,reason) VALUES ('medium.com',$1,'rate_limit')`, until)
	defer exec(`DELETE FROM public.http_limits WHERE key='medium.com'`)

	list, err := l.Feeds(ctx)
	if err != nil || len(list) != 9 {
		t.Fatal("список всех подписок", len(list), err)
	}
	var sub int64
	if err := l.conn.QueryRow(ctx, `SELECT subscription_id FROM subscriptions WHERE feed_id=$1 AND source_id IS NULL`, id).Scan(&sub); err != nil {
		t.Fatal(err)
	}
	want := store.DirectFeed{ID: id, SubscriptionID: sub, Revision: 2, Host: "rss.medium.com", State: "priming", IntervalMinutes: 15,
		EnabledAt: fixtureTime, NextPollAt: fixtureTime, LimitedUntil: until, LeaseUntil: lease.Until}
	if list[len(list)-1] != want {
		t.Fatal("подпись, общий лимит, аренда или неизвестные сроки")
	}
	shown := fmt.Sprint(list)
	for _, secret := range []string{"https://", "private-path", "private-query", "private-995-test", lease.Token, lease.URLDigest, `"safe"`} {
		if strings.Contains(shown, secret) {
			t.Fatal("закрытые данные в списке подписок")
		}
	}
	var retired, blocked, retry, success int
	for i, f := range list {
		if i > 0 && list[i-1].ID >= f.ID {
			t.Fatal("порядок подписок")
		}
		if f.State == "retired" {
			retired++
		}
		if f.BlockedReason != "" && f.Error == f.BlockedReason && f.ErrorCount > 0 {
			blocked++
		}
		if f.Host == "origin.example" && f.Error == "HTTP 503" && f.Attempts == 2 && f.LastAttemptAt > f.LastSuccessAt &&
			f.RetryAt == f.LastAttemptAt+600000 && f.NextPollAt == f.LastAttemptAt+300000 && f.LimitedUntil == 0 {
			retry++
		}
		if f.Name == "Подборка" && f.Format == "Atom" && f.Summary != "" && f.LastSuccessAt > f.BaselineAt && f.BaselineAt > f.EnabledAt {
			success++
		}
	}
	if retired != 3 || blocked != 1 || retry != 1 || success != 1 {
		t.Fatal("отписка, блокировка, повтор или успешный выпуск", retired, blocked, retry, success)
	}

	report, err := l.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	counts := make(map[string]int64)
	for _, field := range strings.Fields(report) {
		key, value, _ := strings.Cut(field, "=")
		n, err := strconv.ParseInt(value, 10, 64)
		if _, exists := counts[key]; err != nil || n < 0 || exists {
			t.Fatal("статус должен содержать только числовые счётчики без повторов")
		}
		counts[key] = n
	}
	// Из 15 происхождений — 7 находок. У шести есть статья, в том числе у пропущенной до добавления через API.
	for key, want := range map[string]int64{
		"feeds": 9, "feeds_paused": 2, "feeds_priming": 1, "feeds_active": 3, "feeds_retired": 3, "feeds_blocked": 1,
		"discoveries": 7, "discoveries_new": 1, "discoveries_skipped": 0, "discoveries_saved": 6,
	} {
		if got, ok := counts[key]; !ok || got != want {
			t.Errorf("%s: %d вместо %d", key, got, want)
		}
	}
	for _, key := range []string{"articles", "snapshots", "artifacts", "needs_check", "batches", "schedules", "jobs", "attempts", "queued", "running", "retry_wait", "succeeded", "failed", "cancelled", "outbox_pending", "outbox_retry"} {
		if _, ok := counts[key]; !ok {
			t.Errorf("нет счётчика %s", key)
		}
	}
	if counts["jobs"] != counts["queued"]+counts["running"]+counts["retry_wait"]+counts["succeeded"]+counts["failed"]+counts["cancelled"] ||
		counts["articles"] == 0 || counts["snapshots"] == 0 || counts["artifacts"] < counts["snapshots"] ||
		counts["retry_wait"] == 0 || counts["outbox_pending"] == 0 || counts["outbox_pending"] < counts["outbox_retry"] {
		t.Fatal("несогласованные счётчики очереди или архива")
	}

	var jobs, attempts, failed int64
	if err := l.conn.QueryRow(ctx, `SELECT count(*),sum(attempts),count(*) FILTER(WHERE failure IS NOT NULL AND NOT cancelled)
		FROM public.jobs WHERE NOT superseded`).Scan(&jobs, &attempts, &failed); err != nil {
		t.Fatal(err)
	}
	if counts["jobs"] != jobs || counts["attempts"] != attempts || counts["failed"] != failed {
		t.Errorf("замена резерва не должна добавлять задание, попытки и ошибку: получено %d/%d/%d, нужно %d/%d/%d", counts["jobs"], counts["attempts"], counts["failed"], jobs, attempts, failed)
	}

	var discovery int64
	if err := l.conn.QueryRow(ctx, `SELECT discovery_id FROM public.discoveries WHERE article_id IS NULL`).Scan(&discovery); err != nil {
		t.Fatal(err)
	}
	if err := l.DecideDiscovery(ctx, discovery, "new", "skip", fixtureTime); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := l.DecideDiscovery(ctx, discovery, "skipped", "restore", fixtureTime); err != nil {
			t.Fatal(err)
		}
	}()
	after, err := l.Status(ctx)
	if err != nil || after != strings.NewReplacer("discoveries_new=1", "discoveries_new=0", "discoveries_skipped=0", "discoveries_skipped=1").Replace(report) {
		t.Fatal("пропуск должен менять только счётчики новых и пропущенных", err)
	}
}
