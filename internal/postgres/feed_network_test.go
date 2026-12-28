//go:build slice

package postgres

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jtprogru/afterlink/internal/feeds"
	"github.com/jtprogru/afterlink/internal/httpclient"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

const (
	limitedFeed  = "https://rss.habr.com/private-marker/rss?token=first%2Dmarker"
	siblingFeed  = "https://rss.habr.com/private-marker/rss?token=second%2Dmarker"
	retryingFeed = "https://other.example/rss?tag=a&tag=b"
	emptyRSS     = `<rss version="2.0"><channel></channel></rss>`
)

// Сроки этих трёх лент наступают раньше следующего опроса лент TestFeedParallel.
func TestFeedNetwork(t *testing.T) {
	ctx := t.Context()
	l, err := Open(ctx, connectSlice(t, ctx), sliceBucket(t, "afterlink-slice"))
	if err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{limitedFeed, siblingFeed, retryingFeed} {
		id, added, err := l.AddFeed(ctx, "", raw, 5)
		if err != nil || !added || l.ControlFeed(ctx, id, 1, "enable", fixtureTime) != nil {
			t.Fatal("подписка", err)
		}
	}
	var got []string
	c := &httpclient.Client{Now: func() time.Time { return time.UnixMilli(fixtureTime) }, Policy: httpclient.DefaultPolicy()}
	c.Policy.MaxAttempts = 2
	c.Transport = sliceTransport(func(r *http.Request) (*http.Response, error) {
		got = append(got, r.URL.String())
		status, delay := 503, "30"
		if r.URL.String() == limitedFeed {
			status, delay = 429, "60"
		}
		return &http.Response{StatusCode: status, Header: http.Header{"Retry-After": {delay}}}, nil
	})
	var report strings.Builder
	err = feeds.PollDue(ctx, l, c, &report)
	if !errors.Is(err, feeds.ErrPollFailed) || !slices.Equal(got, []string{limitedFeed, retryingFeed}) || strings.Contains(report.String(), "marker") || !strings.Contains(report.String(), "Лент: 3; ошибок: 2") {
		t.Fatal("429 не изолирован в группе или раскрыт адрес", err)
	}
	p, err := l.Processing(ctx, 0, fixtureTime)
	if err != nil || !slices.Equal(p.RateLimited, []string{"habr.com"}) || len(p.History) != 0 {
		t.Fatal("нет 429 без заданий", err)
	}
}

// Новый процесс после перезапуска PostgreSQL и RustFS.
func TestFeedResume(t *testing.T) {
	ctx := t.Context()
	l, err := Open(ctx, connectSlice(t, ctx), sliceBucket(t, "afterlink-slice"))
	if err != nil {
		t.Fatal(err)
	}
	var ids [3]int64
	for i, raw := range []string{limitedFeed, siblingFeed, retryingFeed} {
		delay := []int64{60000, 0, 30000}[i]
		err := l.conn.QueryRow(ctx, `SELECT feed_id FROM feeds WHERE url=$1 AND coalesce(retry_at-$2,0)=$3 AND attempts=$4 AND lease_token IS NULL`, raw, fixtureTime, delay, min(delay, 1)).Scan(&ids[i])
		if err != nil {
			t.Fatal("срок или бюджет после перезапуска", i, err)
		}
	}
	a := queueArticle(t, ctx, l, "42")
	j, err := l.StartDownload(ctx, a.ArticleID(), 0)
	if err != nil {
		t.Fatal(err)
	}
	now := int64(fixtureTime + 29999)
	gate := func(until int64) {
		t.Helper()
		got, err := l.PageGate(j, 1).Reserve(ctx, []string{"habr.com"}, func() int64 { return now }, 5000)
		if err != nil || got != until {
			t.Fatal("лимит статьи", got, err)
		}
	}
	gate(fixtureTime + 60000)
	c := &httpclient.Client{Now: func() time.Time { return time.UnixMilli(now) }, Policy: httpclient.DefaultPolicy()}
	c.Policy.MinDelay, c.Policy.MaxDelay, c.Policy.MaxAttempts = 5*time.Second, 5*time.Second, 2
	poll := func(want string, status int) {
		t.Helper()
		gets := 0
		c.Transport = sliceTransport(func(r *http.Request) (*http.Response, error) {
			gets++
			if r.URL.String() != want || len(r.Header.Values("If-None-Match")) != 0 || r.Header.Get("Referer")+r.Header.Get("Authorization")+r.Header.Get("Cookie") != "" {
				t.Fatal("лишний GET или чужие заголовки")
			}
			return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/rss+xml"}, "Etag": {`"local"`}, "Retry-After": {"10"}}, Body: io.NopCloser(strings.NewReader(emptyRSS))}, nil
		})
		err := feeds.PollDue(ctx, l, c, io.Discard)
		var wantErr error
		if status == 503 {
			wantErr = feeds.ErrPollFailed
		}
		if (gets == 0) != (want == "") || gets > 1 || !errors.Is(err, wantErr) {
			t.Fatalf("время +%d: GET=%d, %v", now-fixtureTime, gets, err)
		}
	}
	poll("", 0)
	now++
	poll(retryingFeed, 200)
	now = fixtureTime + 59999
	poll("", 0)
	now++
	poll(siblingFeed, 200) // Просроченная вторая лента раньше повтора первой.
	gate(now + 5000)
	now += 5000
	poll(limitedFeed, 503)
	now += 10000
	poll("", 0)
	gate(0)
	var ok bool
	err = l.conn.QueryRow(ctx, `SELECT attempts=0 AND retry_at=$2 AND error_count=2 AND baseline_at IS NULL FROM public.direct_feeds WHERE feed_id=$1`, ids[0], fixtureTime+365000).Scan(&ok)
	if err != nil || !ok {
		t.Fatal("последняя попытка сократила интервал", err)
	}
	testRejectedIssues(t, l, ids[1], c, &now)
	now += 300000
	testPersonalIssue(t, l, ids[1], c, now)
	testBlogSubscription(t, l, now)
	testGenericHistory(t, l, now)
}

func testBlogSubscription(t *testing.T, l *Library, now int64) {
	t.Helper()
	ctx := t.Context()
	const blog = "https://www.toptal.com/developers/blog"
	const article = "https://www.toptal.com/developers/android/example-post"
	page, err := httpclient.ValidateBlogURL(blog)
	if err != nil {
		t.Fatal(err)
	}
	links := feeds.DiscoverLinks(page, []byte(`<a title="RSS" href="/developers/blog.rss">RSS</a>`))
	if len(links) != 1 || links[0] != blog+".rss" {
		t.Fatal("не найдена лента")
	}
	id, added, err := l.AddFeed(ctx, "Блог", links[0], 30)
	if err != nil || !added || l.ControlFeed(ctx, id, 1, "retire", now) != nil {
		t.Fatal("отменённая подписка", err)
	}
	if err := l.EditFeed(ctx, id, 2, "Архив", 5); err != nil {
		t.Error("нельзя изменить отменённую подписку", err)
	}
	const mask = blog + "/*"
	var bad int64
	err = l.conn.QueryRow(ctx, `WITH added AS (
		INSERT INTO public.feeds(host,url,url_digest,error_code,error_count,interval_minutes)
		VALUES ('www.toptal.com',$1,$2,'HTTP 406',1,1440) RETURNING feed_id)
		INSERT INTO public.subscriptions(feed_id,name,state,enabled_at)
		SELECT feed_id,'Ошибка','priming',$3 FROM added RETURNING feed_id`, mask, feeds.Digest(mask), now).Scan(&bad)
	if err != nil {
		t.Fatal(err)
	}
	if due, err := l.DueFeeds(ctx, now); err != nil || slices.Contains(due, bad) {
		t.Error("маска попала в опрос", err)
	}
	if _, _, err := l.AddFeed(ctx, "", mask, 30); !errors.Is(err, store.ErrInvalid) {
		t.Error("принята маска вместо адреса", err)
	}
	deny := &httpclient.Client{Now: func() time.Time { return time.UnixMilli(now) }, Policy: httpclient.DefaultPolicy(), Transport: sliceTransport(func(*http.Request) (*http.Response, error) {
		t.Fatal("GET по маске вместо RSS")
		return nil, nil
	})}
	if _, err := feeds.PollOne(ctx, l, deny, bad, 1); !errors.Is(err, store.ErrInvalid) {
		t.Fatal("ручной опрос маски", err)
	}
	rows, err := l.Feeds(ctx)
	if err != nil || !rows[len(rows)-1].URLMask {
		t.Fatal("не отмечена маска", err)
	}
	if _, err := l.ReplaceFeed(ctx, bad, 2, links[0]); !errors.Is(err, store.ErrConflict) {
		t.Fatal("устаревшая форма", err)
	}
	if _, err := l.ReplaceFeed(ctx, bad, 1, mask); !errors.Is(err, store.ErrInvalid) {
		t.Fatal("замена на маску", err)
	}
	if got, err := l.ReplaceFeed(ctx, bad, 1, links[0]); err != nil || got != id {
		t.Fatal("не восстановлена исходная лента", got, err)
	}
	var ok bool
	err = l.conn.QueryRow(ctx, `SELECT a.state='paused' AND a.url=$3 AND a.name='Архив' AND a.interval_minutes=5 AND b.state='retired' AND b.url IS NULL AND b.error_code='HTTP 406' FROM public.direct_feeds a,public.direct_feeds b WHERE a.feed_id=$1 AND b.feed_id=$2`, id, bad, links[0]).Scan(&ok)
	if err != nil || !ok {
		t.Fatal("утрачена история или изменены настройки", err)
	}
	if err := l.RestoreFeed(ctx, bad, 2, mask); !errors.Is(err, store.ErrInvalid) {
		t.Fatal("восстановлена маска", err)
	}
	if err := l.ControlFeed(ctx, id, 4, "enable", now); err != nil {
		t.Fatal("включение", err)
	}
	other, _, err := l.AddFeed(ctx, "Другая", "https://blog.example/rss", 15)
	if err != nil {
		t.Fatal(err)
	}
	for _, duplicate := range []string{links[0], "https://blog.example/rss"} {
		if _, err := l.ReplaceFeed(ctx, other, 1, duplicate); !errors.Is(err, store.ErrConflict) {
			t.Fatal("замена на действующую подписку", err)
		}
	}
	if next, err := l.ReplaceFeed(ctx, other, 1, "https://blog.example/atom"); err != nil || next == other {
		t.Fatal("замена на новый адрес или откат после конфликта", err)
	}
	var gets int
	c := &httpclient.Client{Now: func() time.Time { return time.UnixMilli(now) }, Policy: httpclient.DefaultPolicy(), Transport: sliceTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != blog+".rss" {
			t.Fatal("запрошена статья вместо ленты")
		}
		gets++
		body := `<rss version="2.0"><channel><item><link>https://www.toptal.com/developers/java/old</link><pubDate>Mon, 01 Jan 2024 00:00:00 GMT</pubDate></item>`
		if gets > 1 {
			body += `<item><title>Пример</title><link>` + article + `</link><guid isPermaLink="false">example-post</guid></item>`
		}
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/rss+xml"}}, Body: io.NopCloser(strings.NewReader(body + `</channel></rss>`))}, nil
	})}
	for i, want := range []int{1, 2, 2} {
		if _, err = feeds.PollOne(ctx, l, c, id, 0); err != nil {
			t.Fatal(err)
		}
		p, err := l.Inbox(ctx, store.InboxFilter{State: "new", Sort: "seen", Page: 1, SubscriptionID: directSubscriptionID(t, l, id)})
		if err != nil || gets != i+1 || len(p.Items) != want || i > 0 && p.Items[0].URL != article || !p.Items[0].Supported || p.Items[0].ArticleID != "" {
			t.Fatal("текущий выпуск, адаптер Toptal или повтор", i, len(p.Items), err)
		}
		now += 300000
	}
	testCurrentImport(t, l, now)
	testToptalHistory(t, l, id, now)
}

func testCurrentImport(t *testing.T, l *Library, now int64) {
	t.Helper()
	ctx := t.Context()
	secret := strings.Repeat("ab", 16)
	raw := "https://habr.com/ru/rss/feed/" + secret + "/"
	id, ok, err := l.CreateFeed(ctx, "Персональная", raw, 5, &now)
	if err != nil || !ok {
		t.Fatal("создание подписки", err)
	}
	// Имитируем прежнюю версию: выпуск просмотрен, сохранены лишь отпечатки.
	var body strings.Builder
	var digests []string
	body.WriteString(`<rss version="2.0"><channel>`)
	for n := 86227; n < 86327; n++ {
		addr, err := source.Resolve(fmt.Sprintf("https://habr.com/ru/articles/%d/", n))
		if err != nil {
			t.Fatal(err)
		}
		digests = append(digests, feeds.Digest(store.ArticleIdentity(addr)))
		fmt.Fprintf(&body, `<item><link>%s</link><title>Статья %d</title><pubDate>Sat, 01 Jan 2000 00:00:00 GMT</pubDate></item>`, addr.URL, n)
	}
	body.WriteString(`</channel></rss>`)
	_, err = l.conn.Exec(ctx, `WITH activated AS (
		UPDATE public.subscriptions SET state='active',baseline_at=$2 WHERE feed_id=$1 AND source_id IS NULL AND state='priming' RETURNING feed_id)
		UPDATE public.feeds SET last_success_at=$2,format='RSS',etag='"same"' WHERE feed_id IN (SELECT feed_id FROM activated)`, id, now)
	if err != nil {
		t.Fatal(err)
	}
	_, err = l.conn.Exec(ctx, `WITH seen AS (
		INSERT INTO public.feed_seen SELECT $1,d,$3,$3 FROM unnest($2::text[]) d RETURNING feed_id,identity_digest)
		INSERT INTO public.subscription_seen SELECT subscription_id,feed_id,identity_digest FROM seen JOIN public.direct_feeds USING(feed_id)`, id, digests, now)
	if err != nil {
		t.Fatal(err)
	}
	gets := 0
	c := &httpclient.Client{Now: func() time.Time { return time.UnixMilli(now) }, Policy: httpclient.DefaultPolicy(), Transport: sliceTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != raw || r.Header.Get("If-None-Match") != "" {
			t.Fatal("лишний GET или условный импорт")
		}
		gets++
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/rss+xml"}, "Etag": {`"same"`}}, Body: io.NopCloser(strings.NewReader(body.String()))}, nil
	})}
	for i := 1; i <= 2; i++ {
		now += 300000
		report, err := feeds.ImportCurrent(ctx, l, c, id, 1)
		if err != nil || gets != i || strings.Contains(report, secret) {
			t.Fatal("импорт", err, gets)
		}
		var count int
		err = l.conn.QueryRow(ctx, `SELECT count(*) FROM public.discovery_origins JOIN public.discoveries USING(discovery_id) WHERE feed_id=$1 AND article_id IS NULL`, id).Scan(&count)
		if err != nil || count != 100 {
			t.Fatal("не все ссылки или создана статья", count, err)
		}
		p, err := l.Inbox(ctx, store.InboxFilter{State: "all", Sort: "seen", Page: 1, SubscriptionID: directSubscriptionID(t, l, id), Query: "86227"})
		if err != nil || len(p.Items) != 1 || p.Items[0].URL != "https://habr.com/ru/articles/86227/" || p.Items[0].ArticleID != "" || len(p.Items[0].Feeds) != 1 {
			t.Fatal("расхождение после импорта", err)
		}
		d := p.Items[0]
		if i == 1 {
			if l.DecideDiscovery(ctx, d.ID, "new", "skip", now) != nil || l.SetReaction(ctx, d.ID, "none", "like") != nil {
				t.Fatal("решение или отметка")
			}
		} else if d.Decision != "skipped" || d.Reaction != "like" {
			t.Fatal("импорт сбросил выбор")
		}
	}
}

func testPersonalIssue(t *testing.T, l *Library, id int64, c *httpclient.Client, now int64) {
	t.Helper()
	ctx := t.Context()
	const body = `<rss version="2.0"><channel>
		<item><link>https://news.example/second-marker</link></item>
		<item><link>https://habr.com/ru/articles/81623/</link><guid>private-marker</guid>
		<title>second%2Dmarker</title><author>private-marker</author></item></channel></rss>`
	gets := 0
	c.Transport = sliceTransport(func(r *http.Request) (*http.Response, error) {
		gets++
		if r.URL.String() != siblingFeed {
			t.Fatal("переход к публикации без выбора")
		}
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/rss+xml"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	if report, err := feeds.PollOne(ctx, l, c, id, 0); err != nil || gets != 1 || strings.Contains(report, "marker") {
		t.Fatal("приём персональной ленты", err)
	}
	var export strings.Builder
	if _, _, err := l.ExportFeeds(ctx, &export, ""); err != nil || !strings.Contains(export.String(), siblingFeed) {
		t.Fatal("утрачен исходный адрес в экспорте", err)
	}
	page, err := l.Inbox(ctx, store.InboxFilter{SubscriptionID: directSubscriptionID(t, l, id), State: "new", Sort: "seen", Page: 1})
	if err != nil || len(page.Items) != 1 || page.Items[0].Title != "" || page.Items[0].Author != "" || page.Items[0].URL != "https://habr.com/ru/articles/81623/" {
		t.Fatal("отражение в ссылке или метаданных", err)
	}
	if err := l.DecideDiscovery(ctx, page.Items[0].ID, "new", "save", now); err != nil {
		t.Fatal(err)
	}
	a, err := source.Resolve(page.Items[0].URL)
	if err != nil {
		t.Fatal(err)
	}
	raw := `<article data-article-id="81623"><h1>Проверка</h1><div id="post-content-body"><p>Искомый текст</p></div></article>`
	if _, err := l.SaveBrowserHTML(ctx, a.ArticleID(), 0, []byte(raw)); err != nil {
		t.Fatal(err)
	}
	if n, err := l.UpdateIndex(ctx); err != nil || n != 1 {
		t.Fatal("доставка Markdown", n, err)
	}
	if _, ok, err := l.FindFirst(ctx, "marker"); err != nil || ok {
		t.Fatal("маркер в поиске", err)
	}
	stats, err := l.WalkArchive(ctx, func(a store.Artifact, data []byte) error {
		if strings.Contains(a.Key, "marker") || strings.Contains(string(data), "marker") {
			t.Fatal("маркер в архиве")
		}
		return nil
	})
	if err != nil || stats.Objects != 2 || gets != 1 {
		t.Fatal("ожидалась только ручная пара и один GET ленты", err)
	}
}

func testRejectedIssues(t *testing.T, l *Library, id int64, c *httpclient.Client, now *int64) {
	t.Helper()
	const entry = `<item><link>https://habr.com/ru/articles/81622/</link></item>`
	lastSuccess := *now + 300000
	for _, tc := range []struct {
		status int
		body   string
	}{
		{304, ""}, {200, `<rss version="2.0"><channel>` + entry + `<item>`},
		{200, strings.Replace(emptyRSS, "</channel>", strings.Repeat(entry, 1001)+"</channel>", 1)},
		{200, strings.Repeat(" ", 5<<20) + emptyRSS}, {301, ""}, {302, ""}, {307, ""}, {308, ""},
		{0, ""}, {-1, ""}, {401, ""}, {403, ""},
	} {
		*now += 300000
		ctx, cancel := context.WithCancel(t.Context())
		calls := 0
		body := strings.NewReader(tc.body)
		c.Transport = sliceTransport(func(r *http.Request) (*http.Response, error) {
			calls++
			if r.URL.String() != siblingFeed || r.Header.Get("If-None-Match") != `"local"` {
				t.Fatal("неверный адрес или валидатор")
			}
			switch tc.status {
			case 0:
				return nil, &url.Error{Op: "Get", URL: siblingFeed, Err: context.DeadlineExceeded}
			case -1:
				cancel()
				return nil, context.Canceled
			}
			return &http.Response{StatusCode: tc.status, ContentLength: -1, Header: http.Header{"Content-Type": {"application/rss+xml"}, "Etag": {`"second-marker"`}, "Location": {limitedFeed}}, Body: io.NopCloser(body)}, nil
		})
		report, err := feeds.PollOne(ctx, l, c, id, 0)
		cancel()
		if read := len(tc.body) - body.Len(); read > (5<<20)+1 {
			t.Fatal("превышен лимит чтения потока", read)
		}
		want := feeds.ErrPollFailed
		switch tc.status {
		case 304:
			want = nil
		case -1:
			want = context.Canceled
		}
		if !errors.Is(err, want) || calls != 1 || strings.Contains(report, "marker") {
			t.Fatal("ответ", tc.status, calls, err)
		}
		var revision int64
		blocked := tc.status == 401 || tc.status == 403
		err = l.conn.QueryRow(t.Context(), `SELECT revision FROM feeds WHERE feed_id=$1 AND lease_token IS NULL
			AND etag='"local"' AND last_success_at=$2 AND (blocked_reason IS NOT NULL)=$3
			AND strpos(coalesce(error_code,'')||summary,'marker')=0 AND NOT EXISTS(SELECT FROM feed_seen WHERE feed_id=$1)`, id, lastSuccess, blocked).Scan(&revision)
		if err != nil {
			t.Fatal("изменён выпуск, прежний валидатор или блокировка", tc.status, err)
		}
		if blocked {
			if _, err := feeds.PollOne(t.Context(), l, c, id, revision); err == nil || calls != 1 {
				t.Fatal("GET до разблокировки")
			}
			if err := l.ControlFeed(t.Context(), id, revision, "unblock", *now); err != nil {
				t.Fatal(err)
			}
		}
	}
}
