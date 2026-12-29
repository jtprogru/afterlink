//go:build slice

package postgres

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jtprogru/afterlink/internal/feeds"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

func TestExportFeedIntegrity(t *testing.T) {
	const host = "export.example"
	raw := "https://export.example/feed?a=ru%2Fen&token=one"
	f := exportFeed{ID: 1, Name: "Лента", URL: &raw, State: "paused", IntervalMinutes: 5}
	digest := feeds.Digest(raw)
	if !f.valid(host, digest) || f.valid("other.example", digest) || f.valid(host, feeds.Digest("other")) {
		t.Fatal("проверка хоста или отпечатка")
	}
	for _, bad := range []string{"https://EXPORT.example/", "https://export.example/?password=test", "https://user@export.example/"} {
		f.URL = &bad
		if f.valid(host, feeds.Digest(bad)) {
			t.Fatal("принят ненормализованный или опасный адрес")
		}
	}
	f.URL = nil
	if f.valid(host, digest) {
		t.Fatal("потерян адрес подписки")
	}
	f.State = "retired"
	if !f.valid(host, digest) || f.valid(host+"/path", digest) {
		t.Fatal("проверка отписанной ленты")
	}
	f.URL = &raw
	if f.valid(host, digest) {
		t.Fatal("сохранён адрес после отписки")
	}
}

func testExports(t *testing.T, ctx context.Context, l *Library) {
	t.Helper()
	var start int64
	var urls []string
	if err := l.conn.QueryRow(ctx, `SELECT coalesce(max(seq),0),array_agg(url ORDER BY seq) FROM public.articles`).Scan(&start, &urls); err != nil {
		t.Fatal(err)
	}
	var ids []string
	_, err := l.sliceConn().CopyFrom(ctx, pgx.Identifier{"public", "articles"}, []string{"id", "adapter", "external_key", "url", "seq"}, pgx.CopyFromSlice(501, func(i int) ([]any, error) {
		a, err := source.Resolve(fmt.Sprintf("https://habr.com/ru/articles/%d/", 800501-i))
		ids = append(ids, string(a.ArticleID()))
		urls = append(urls, a.URL)
		return []any{a.ArticleID(), a.Adapter, a.ExternalKey, a.URL, start + int64(i) + 1}, err
	}))
	if err != nil {
		t.Fatal(err)
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := l.conn.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	defer exec(`DELETE FROM public.articles WHERE id=ANY($1)`, ids)
	var out bytes.Buffer
	if n, err := l.ExportArticles(ctx, &out); err != nil || n != len(urls) || out.String() != strings.Join(urls, "\n")+"\n" {
		t.Fatal("состав или порядок статей", n, err)
	}
	r, w := io.Pipe()
	_ = r.Close()
	if _, err := l.ExportArticles(ctx, w); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatal("ошибка записи статей", err)
	}
	if _, _, err := l.ExportFeeds(ctx, w, ""); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatal("ошибка записи лент", err)
	}
	exec(`UPDATE public.articles SET external_key='broken' WHERE id=$1`, ids[0])
	if _, err := l.ExportArticles(ctx, io.Discard); !errors.Is(err, store.ErrConflict) {
		t.Fatal("несовпадение ключа статьи", err)
	}

	add := func(token string) int64 {
		t.Helper()
		id, inserted, err := l.AddFeed(ctx, "Подборка", "https://export.example/rss?a=ru%2Fen&token="+token, 15)
		if err != nil || !inserted {
			t.Fatal("добавление подписки", err)
		}
		return id
	}
	live := add("one")
	defer exec(`DELETE FROM public.feeds WHERE feed_id=$1`, live)
	defer exec(`DELETE FROM public.subscriptions WHERE source_id IS NULL AND feed_id=$1`, live)
	retired := add("two")
	defer exec(`DELETE FROM public.feeds WHERE feed_id=$1`, retired)
	defer exec(`DELETE FROM public.subscriptions WHERE source_id IS NULL AND feed_id=$1`, retired)
	exec(`UPDATE public.feeds SET format='Atom',blocked_reason='secret',etag='secret' WHERE feed_id=$1`, live)
	exec(`UPDATE public.subscriptions SET name='' WHERE feed_id=$1 AND source_id IS NULL`, retired)
	if err := l.ControlFeed(ctx, retired, 1, "retire", fixtureTime); err != nil {
		t.Fatal(err)
	}
	// После testFeeds, testIntake и testFeedRaces уже есть 2 неизвестных, 1 Atom и 5 RSS (3 отписаны).
	export := func(format string, active, history int) []byte {
		t.Helper()
		var buf bytes.Buffer
		n, unknown, err := l.ExportFeeds(ctx, &buf, format)
		if err != nil || n != active+history || unknown != 3 {
			t.Fatal("сводка", format, n, unknown, err)
		}
		var doc struct {
			Version        int
			Feeds, Retired []json.RawMessage
		}
		if err := json.Unmarshal(buf.Bytes(), &doc); err != nil || doc.Version != 2 || len(doc.Feeds) != active || len(doc.Retired) != history || doc.Retired == nil {
			t.Fatal("состав выгрузки", format, err)
		}
		for i, group := range [][]json.RawMessage{doc.Feeds, doc.Retired} {
			isRetired := i == 1
			var last int64
			for _, item := range group {
				var f struct {
					ID            int64
					Format, State string
				}
				if json.Unmarshal(item, &f) != nil || f.ID <= last || format != "" && !strings.EqualFold(f.Format, format) {
					t.Fatal("порядок или фильтр лент", format)
				}
				if (f.State == "retired") != isRetired || bytes.Contains(item, []byte(`"url":`)) == isRetired {
					t.Fatal("группа или адрес ленты", f.ID)
				}
				last = f.ID
			}
		}
		return buf.Bytes()
	}
	all := export("", 6, 4)
	if !bytes.Equal(all, export("", 6, 4)) || bytes.Contains(all, []byte("secret")) || bytes.Contains(all, []byte("subscriptions")) {
		t.Fatal("нестабильная выгрузка или лишние поля")
	}
	for _, want := range []string{
		fmt.Sprintf(`{"id":%d,"name":"Подборка","url":"https://export.example/rss?a=ru%%2Fen&token=one","interval_minutes":15,"format":"Atom","state":"paused","blocked":true}`, live),
		fmt.Sprintf(`{"id":%d,"name":"","host":"export.example","interval_minutes":15,"format":null,"state":"retired","blocked":false}`, retired),
		"https://gate.example/?token=one", "https://gate.example/?token=two",
	} {
		if !bytes.Contains(all, []byte(want)) {
			t.Fatal("потеряны данные подписки")
		}
	}
	export("rss", 2, 3)
	export("atom", 2, 0)
	if _, _, err := l.ExportFeeds(ctx, io.Discard, "xml"); !errors.Is(err, store.ErrInvalid) {
		t.Fatal("недопустимый формат", err)
	}
	exec(`UPDATE public.feeds SET url_digest=$2 WHERE feed_id=$1`, live, feeds.Digest("other"))
	if _, _, err := l.ExportFeeds(ctx, io.Discard, "rss"); !errors.Is(err, store.ErrConflict) || strings.Contains(err.Error(), "export.example") {
		t.Fatal("повреждение ленты вне фильтра или раскрытие адреса")
	}
}
