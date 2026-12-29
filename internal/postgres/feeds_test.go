//go:build slice

package postgres

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jtprogru/afterlink/internal/feeds"
	"github.com/jtprogru/afterlink/internal/store"
)

func testFeeds(t *testing.T, ctx context.Context, l, second *Library) {
	t.Helper()
	const raw = "https://gate.example/?token=one"
	const other = "https://gate.example/?token=two"
	for _, interval := range []int{4, 1441} {
		if _, _, err := l.AddFeed(ctx, "", raw, interval); !errors.Is(err, store.ErrInvalid) {
			t.Fatal("интервал вне диапазона", err)
		}
	}
	if _, _, err := l.AddFeed(ctx, "", raw+"#fragment", 30); !errors.Is(err, store.ErrInvalid) {
		t.Fatal("небезопасный адрес", err)
	}
	id, inserted, err := l.AddFeed(ctx, "Лента", "https://GATE.example?token=one", 0)
	if err != nil || !inserted {
		t.Fatal("добавление", err)
	}
	if got, added, err := second.AddFeed(ctx, "Дубль", raw, 5); err != nil || added || got != id {
		t.Fatal("повторное добавление", err)
	}
	b, added, err := second.AddFeed(ctx, "Лента", other, 30)
	if err != nil || !added || b == id {
		t.Fatal("другой адрес с тем же именем", err)
	}
	now := int64(1000)
	clock := func() time.Time { return time.UnixMilli(now) }
	ms := func() int64 { return now }
	control := func(feed, rev int64, action string) {
		t.Helper()
		if err := second.ControlFeed(ctx, feed, rev, action, now); err != nil {
			t.Fatal(action, err)
		}
	}
	claim := func(feed, rev int64) store.FeedLease {
		t.Helper()
		f, err := l.ClaimFeed(ctx, feed, rev, clock, time.Second, 2)
		if err != nil {
			t.Fatal("аренда", err)
		}
		return f
	}
	due := func(want ...int64) {
		t.Helper()
		got, err := second.DueFeeds(ctx, now)
		if err != nil || !slices.Equal(got, want) {
			t.Fatal("сроки", got, want, err)
		}
	}
	due()
	if _, err := l.ClaimFeed(ctx, id, 1, clock, time.Second, 2); !errors.Is(err, store.ErrConflict) {
		t.Fatal("ручной опрос на паузе", err)
	}
	control(id, 1, "enable")
	control(b, 1, "enable")
	due(id, b)
	f := claim(id, 0)
	if f.Token == "" || f.URL != raw || f.URLDigest != feeds.Digest(raw) || f.Host != "gate.example" || !f.Priming || f.EnabledAt != now || f.Interval != 1800000 || f.FinalAttempt {
		t.Fatal("неверные настройки первой проверки")
	}
	if held, err := second.ClaimFeed(ctx, id, 2, clock, time.Second, 2); err != nil || held.Token != "" || held.Until != f.Until {
		t.Fatal("повторный захват", err)
	}
	due(b)
	gate := l.FeedGate(f)
	groups := []string{f.Host}
	discovery := second.DiscoveryGate(f.Host)
	for _, host := range []string{"127.0.0.1", "blog.internal", "gate.example/path", "bad_.habr.com"} {
		g := l.DiscoveryGate(host)
		keys := []string{feeds.Group(host)}
		if _, err := g.Reserve(ctx, keys, ms, 100); err == nil || g.Extend(ctx, keys, 5000) == nil {
			t.Fatal("поиск с недопустимым хостом", host)
		}
	}
	for _, keys := range [][]string{nil, {"wrong.example"}, {f.Host, "wrong.example"}} {
		if _, err := discovery.Reserve(ctx, keys, ms, 100); err == nil || discovery.Extend(ctx, keys, 5000) == nil {
			t.Fatal("поиск с чужой группой", keys)
		}
		if _, err := gate.Reserve(ctx, keys, ms, 100); err == nil || gate.Extend(ctx, keys, 5000) == nil {
			t.Fatal("допущена чужая группа")
		}
	}
	if until, err := gate.Reserve(ctx, groups, ms, 100); err != nil || until != 0 {
		t.Fatal("допуск", until, err)
	}
	if until, err := discovery.Reserve(ctx, groups, ms, 100); err != nil || until != now+100 {
		t.Fatal("опрос ленты не отсрочил поиск", until, err)
	}
	now += 100
	if _, err := gate.Reserve(ctx, groups, ms, 100); !errors.Is(err, store.ErrLease) {
		t.Fatal("вторая попытка с тем же токеном", err)
	}
	// Ответ пришёл после смены формата. Маркер прежний, аренда ещё действительна.
	if _, err := second.conn.Exec(ctx, `UPDATE public.library_meta SET schema_version=schema_version+1`); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(ctx, l.sliceConn(), l.objects); !errors.Is(err, ErrBinding) {
		t.Fatal("открыт несовместимый формат", err)
	}
	if _, err := l.Session(ctx, second.sliceConn()); !errors.Is(err, ErrBinding) {
		t.Fatal("новая сессия на несовместимом формате", err)
	}
	const late = "https://late.example/"
	issue := store.FeedIssue{Format: "RSS", Read: 1, Candidates: []store.FeedCandidate{{
		Key: "guid:late", URL: late, Identity: "url:" + late, Digest: feeds.Digest("url:" + late),
	}}}
	if _, _, err := l.AcceptFeed(ctx, f, clock, issue); !errors.Is(err, ErrBinding) {
		t.Fatal("старый обработчик принял выпуск после смены формата", err)
	}
	if _, err := second.conn.Exec(ctx, `UPDATE public.library_meta SET schema_version=$1`, SchemaVersion); err != nil {
		t.Fatal(err)
	}
	control(id, 2, "retire")
	if _, err := l.FailFeed(ctx, f, clock, "HTTP 429", false, 4000, 1); !errors.Is(err, store.ErrLease) {
		t.Fatal("запись после отписки", err)
	}
	if until, err := discovery.Reserve(ctx, groups, ms, 100); err != nil || until != 0 {
		t.Fatal("поиск после окончания паузы", until, err)
	}
	for _, end := range []int64{2500, 2000} {
		if err := discovery.Extend(ctx, groups, end); err != nil {
			t.Fatal("429 при поиске", err)
		}
	}
	g := claim(b, 0)
	if until, err := l.FeedGate(g).Reserve(ctx, groups, ms, 100); err != nil || until != 2500 {
		t.Fatal("поиск не отсрочил опрос ленты", until, err)
	}
	for _, end := range []int64{4000, 3000} {
		if err := gate.Extend(ctx, groups, end); err != nil {
			t.Fatal("429 после отписки", err)
		}
	}
	if got, added, err := l.AddFeed(ctx, "Дубль", raw, 5); err != nil || added || got != id {
		t.Fatal("дубликат отключённой подписки", err)
	}
	var ok bool
	err = l.conn.QueryRow(ctx, `SELECT url IS NULL AND name='Лента' AND lease_token IS NULL AND attempts=1 AND retry_at=$2 FROM public.direct_feeds WHERE feed_id=$1`, id, f.Until).Scan(&ok)
	if err != nil || !ok {
		t.Fatal("отзыв адреса или страховочная пауза", err)
	}
	if err := l.RestoreFeed(ctx, id, 3, other); !errors.Is(err, store.ErrConflict) {
		t.Fatal("подмена адреса", err)
	}
	if err := l.RestoreFeed(ctx, id, 3, raw); err != nil {
		t.Fatal(err)
	}
	if until, err := second.FeedGate(g).Reserve(ctx, groups, ms, 100); err != nil || until != 4000 {
		t.Fatal("общая пауза", until, err)
	}
	if err := l.ReleaseFeed(ctx, g); err != nil {
		t.Fatal(err)
	}
	now = 4000
	due(b)
	g = claim(b, 0)
	if until, err := l.FeedGate(g).Reserve(ctx, groups, ms, 100); err != nil || until != 0 || g.Attempts != 0 {
		t.Fatal("отказ лимитера израсходовал попытку", until, err)
	}
	if next, err := l.FailFeed(ctx, g, clock, "HTTP 503", false, 10000, 1); err != nil || next != 10000 {
		t.Fatal("повтор", next, err)
	}
	control(b, 2, "pause")
	if err := l.EditFeed(ctx, b, 2, "Устаревшее", 5); !errors.Is(err, store.ErrConflict) {
		t.Fatal("чужая ревизия", err)
	}
	if err := l.EditFeed(ctx, b, 3, "Новое имя", 5); err != nil {
		t.Fatal(err)
	}
	control(b, 4, "enable")
	if early := claim(b, 5); early.Token != "" || early.Until != 10000 {
		t.Fatal("ручной опрос сократил отсрочку")
	}
	now = 10000
	g = claim(b, 0)
	if until, err := l.FeedGate(g).Reserve(ctx, groups, ms, 100); err != nil || until != 0 || !g.FinalAttempt || g.Attempts != 1 {
		t.Fatal("последняя попытка", err)
	}
	now = g.Until
	if _, err := l.FailFeed(ctx, g, clock, "HTTP 503", false, 12000, 0); !errors.Is(err, store.ErrLease) {
		t.Fatal("истёкшая аренда", err)
	}
	if early := claim(b, 5); early.Token != "" || early.Until != 310000 {
		t.Fatal("после сбоя утрачен предел попыток")
	}
	now = 310000
	fresh := claim(b, 0)
	if fresh.Token == "" || fresh.Attempts != 0 || fresh.FinalAttempt {
		t.Fatal("следующий цикл")
	}
	if err := l.ReleaseFeed(ctx, g); err != nil {
		t.Fatal(err)
	}
	if _, err := l.FailFeed(ctx, fresh, clock, "небезопасный адрес", true, 0, 0); err != nil {
		t.Fatal(err)
	}
	now += 300000
	due()
	control(b, 6, "unblock")
	due(b)
	control(b, 7, "pause")

	// Успешный выпуск: редактирование не обнуляет границу и валидаторы.
	if _, err := l.conn.Exec(ctx, `WITH activated AS (
		UPDATE public.subscriptions SET state='active',baseline_at=$2 WHERE feed_id=$1 AND source_id IS NULL RETURNING feed_id)
		UPDATE public.feeds SET last_success_at=$2,etag='v1',attempts=0,retry_at=NULL WHERE feed_id IN (SELECT feed_id FROM activated)`, id, now); err != nil {
		t.Fatal(err)
	}
	if err := l.EditFeed(ctx, id, 4, "Новая подпись", 10); err != nil {
		t.Fatal(err)
	}
	if scheduled := claim(id, 0); scheduled.Token != "" || scheduled.Until != now+600000 {
		t.Fatal("обычный срок не пересчитан")
	}
	manual := claim(id, 5)
	if manual.Token == "" || manual.Priming || manual.ETag != "v1" {
		t.Fatal("ручная проверка активной ленты")
	}
	control(id, 5, "pause")
	control(id, 6, "enable")
	if _, err := l.FeedGate(manual).Reserve(ctx, groups, ms, 100); !errors.Is(err, store.ErrLease) {
		t.Fatal("старый владелец после возобновления", err)
	}
	resumed := claim(id, 0)
	if resumed.Token == "" || !resumed.Priming || resumed.EnabledAt != now || resumed.ETag != "" {
		t.Fatal("после возобновления нужен безусловный GET")
	}
	control(id, 7, "pause")
}
