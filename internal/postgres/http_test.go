//go:build slice

package postgres

import (
	"context"
	"errors"
	"testing"

	"github.com/jtprogru/afterlink/internal/httpclient"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

func testHTTP(t *testing.T, ctx context.Context, l, second *Library) {
	t.Helper()
	groups := []string{"habr.com"}
	at := func(ms int64) func() int64 { return func() int64 { return ms } }
	defer func() {
		if _, err := l.conn.Exec(ctx, `DELETE FROM public.http_limits WHERE key=$1 AND until<=900`, groups[0]); err != nil {
			t.Error(err)
		}
	}()
	prepare := func(key string, expected int64) Job {
		t.Helper()
		a, err := source.Resolve("https://habr.com/ru/articles/" + key + "/")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := l.AddArticles(ctx, []source.Address{a}, fixtureTime); err != nil {
			t.Fatal(err)
		}
		raw := []byte(`<article data-article-id="` + key + `"><h1>Пауза</h1><div id="post-content-body"><p>Проверка допуска</p></div></article>`)
		j, err := l.PrepareManual(ctx, a.ArticleID(), expected, raw)
		if err != nil {
			t.Fatal(err)
		}
		return j
	}
	first, other := prepare("89101", 0), prepare("89102", 0)
	denied := func(j Job, keys []string) {
		t.Helper()
		if until, err := l.HTTPGate(j).Reserve(ctx, keys, at(100), 800); !errors.Is(err, store.ErrLease) || until != 0 {
			t.Fatal("ожидался отказ без расхода", until, err)
		}
	}
	denied(Job{Operation: first.Operation, Token: other.Token}, groups)
	denied(Job{Operation: "missing", Token: first.Token}, groups)
	denied(first, []string{"medium.com"})
	gate := l.HTTPGate(first)
	if _, err := gate.Reserve(ctx, []string{"habr.com", "medium.com"}, at(100), 800); !errors.Is(err, store.ErrInvalid) {
		t.Fatal("лишняя группа", err)
	}
	if err := gate.Extend(ctx, []string{"medium.com"}, 900); err == nil {
		t.Fatal("чужая группа")
	}
	if _, err := l.conn.Exec(ctx, `UPDATE public.jobs SET lease_until=clock_timestamp() WHERE operation_id=$1`, first.Operation); err != nil {
		t.Fatal(err)
	}
	denied(first, groups)
	taken, err := second.Reclaim(ctx, first.Operation)
	if err != nil {
		t.Fatal(err)
	}

	compete := func(now int64, first, second httpclient.Gate) {
		t.Helper()
		results := make(chan int64, 2)
		for _, g := range []httpclient.Gate{first, second} {
			go func() {
				until, err := g.Reserve(ctx, groups, at(now), 100)
				if err != nil {
					t.Error(err)
				}
				results <- until
			}()
		}
		if a, b := <-results, <-results; min(a, b) != 0 || max(a, b) != now+100 {
			t.Fatal("ожидался один допуск на две сессии", a, b)
		}
	}
	compete(100, l.HTTPGate(other), second.HTTPGate(taken))
	compete(200, l.DiscoveryGate("blog.habr.com"), second.DiscoveryGate("habr.com"))
	denied(first, groups)
	for _, until := range []int64{800, 300} {
		if err := gate.Extend(ctx, groups, until); err != nil {
			t.Fatal("429 после смены владельца", err)
		}
	}
	if until, err := second.HTTPGate(other).Reserve(ctx, groups, at(799), 101); err != nil || until != 800 {
		t.Fatal("общая пауза", until, err)
	}
	snapshot, err := l.Publish(ctx, taken)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := l.IndexNext(ctx); err != nil || !ok {
		t.Fatal("индексация тестовой статьи", err)
	}
	denied(taken, groups)
	refresh := prepare("89101", snapshot)
	if _, err := l.conn.Exec(ctx, `UPDATE public.jobs SET expected_snapshot_id=NULL WHERE operation_id=$1`, refresh.Operation); err != nil {
		t.Fatal(err)
	}
	denied(refresh, groups)
	if _, err := l.conn.Exec(ctx, `UPDATE public.jobs SET expected_snapshot_id=$2 WHERE operation_id=$1`, refresh.Operation, snapshot); err != nil {
		t.Fatal(err)
	}
	if _, err := l.conn.Exec(ctx, `UPDATE jobs SET lease_until=clock_timestamp()+interval '30 seconds' WHERE operation_id=$1`, refresh.Operation); err != nil {
		t.Fatal(err)
	}
	if until, err := second.HTTPGate(refresh).Reserve(ctx, groups, at(800), 100); err != nil || until != 0 {
		t.Fatal("пауза должна закончиться", until, err)
	}
	var renewed bool
	if err := l.conn.QueryRow(ctx, `SELECT lease_until>clock_timestamp()+interval '4 minutes' FROM jobs WHERE operation_id=$1`, refresh.Operation).Scan(&renewed); err != nil || !renewed {
		t.Fatal("аренда не продлена при допуске", err)
	}
}
