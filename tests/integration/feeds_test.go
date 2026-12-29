package integration_test

import (
	"context"
	"errors"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jtprogru/afterlink/internal/feeds"
	"github.com/jtprogru/afterlink/internal/httpclient"
	"github.com/jtprogru/afterlink/internal/store"
)

func (f *flow) ClaimFeed(_ context.Context, id, rev int64, clock func() time.Time, lease time.Duration, maxAttempts int) (store.FeedLease, error) {
	f.take("claim-feed")
	if id != f.feed.ID || rev != 2 || clock().UnixMilli() != f.ms || lease != time.Minute || maxAttempts != 3 {
		f.t.Fatal("параметры опроса", id, rev, lease, maxAttempts)
	}
	return f.feed, nil
}
func (f *flow) FeedGate(l store.FeedLease) httpclient.Gate {
	if !reflect.DeepEqual(l, f.feed) {
		f.t.Fatal("чужая аренда ленты")
	}
	return f
}
func (f *flow) AcceptFeed(_ context.Context, l store.FeedLease, clock func() time.Time, i store.FeedIssue) (store.FeedSummary, int64, error) {
	f.take("accept")
	if !reflect.DeepEqual(l, f.feed) || clock().UnixMilli() != f.ms {
		f.t.Fatal("неверная аренда или время принятия выпуска")
	}
	f.issue = i
	return i.Summary(), f.ms + l.Interval, nil
}
func (f *flow) FailFeed(_ context.Context, l store.FeedLease, clock func() time.Time, reason string, blocked bool, retry int64, attempts int) (int64, error) {
	f.take("fail-feed")
	if !reflect.DeepEqual(l, f.feed) || clock().UnixMilli() != f.ms || reason != "HTTP 429" || blocked || retry != f.ms+60000 || attempts != 1 {
		f.t.Fatal("неверная отсрочка", reason, blocked, retry, attempts)
	}
	return retry, nil
}
func (f *flow) throttledFeed() {
	f.t.Helper()
	const raw = "https://habr.com/private-marker/rss?token=secret"
	f.feed = store.FeedLease{ID: 1, Revision: 2, Direct: true, Host: "habr.com", URL: raw, URLDigest: feeds.Digest(raw), Token: "lease", Interval: 1800000}
	f.status = 429
	f.expect("claim-feed reserve GET:feed extend fail-feed")
	report, err := feeds.PollDirect(f.ctx, f, f.client, 1, 2)
	if !errors.Is(err, feeds.ErrPollFailed) || strings.Contains(report, "private-marker") || strings.Contains(report, "secret") {
		f.t.Fatal("небезопасный отчёт или нет ошибки опроса", err)
	}
	f.contains(report, "HTTP 429", "00:01:20")
	f.done()
	f.feed = store.FeedLease{}
}
func (f *flow) Inbox(_ context.Context, filter store.InboxFilter) (store.InboxPage, error) {
	if filter.State != "new" || filter.Sort != "seen" || filter.Page != 1 {
		f.t.Fatal("фильтр находок", filter)
	}
	return f.inbox, nil
}
func (f *flow) DecideDiscovery(_ context.Context, id int64, expected, action string, now int64) error {
	f.take("decision:" + action)
	if id != 1 || expected != "new" || now != f.ms {
		f.t.Fatal("неверное решение", id, expected, now)
	}
	return nil
}

func (f *flow) section(id int64, host, body, format string) {
	f.t.Helper()
	f.ms += 7000
	raw := "https://" + host + "/feed"
	scope := store.FeedScope{ID: id + 10, Host: "notes.example", PathPrefix: "/posts/", Priming: format == ""}
	f.feed = store.FeedLease{ID: id, Revision: 2, Token: "lease", URL: raw, Host: host, URLDigest: feeds.Digest(raw), Interval: 1800000, Scopes: []store.FeedScope{scope}}
	if !scope.Priming {
		f.feed.ETag = `"prior"`
	}
	f.status, f.body = 200, body
	f.expect("claim-feed reserve GET:feed accept")
	if _, err := feeds.PollSection(f.ctx, f, f.client, id, 2); err != nil {
		f.t.Fatal(err)
	}
	f.done()
	f.feed = store.FeedLease{}
	if scope.Priming {
		if f.issue.Format != "RSS" || len(f.issue.Candidates) != 0 {
			f.t.Fatal("непустая граница")
		}
		return
	}
	if f.issue.Format != format || len(f.issue.Candidates) != 1 {
		f.t.Fatal("состав выпуска", f.issue)
	}
	c := f.issue.Candidates[0]
	if c.Address != f.card.Address || c.Identity != store.ArticleIdentity(f.card.Address) || !slices.Equal(c.Matches, []store.FeedScope{scope}) {
		f.t.Fatal("адрес или происхождение", c)
	}
}

func TestGenericArticleEndToEnd(t *testing.T) {
	const raw = "https://notes.example/posts/storage"
	f := newFlow(t, raw)
	const empty = `<rss version="2.0"><channel></channel></rss>`
	f.section(1, "notes.example", empty, "")
	f.section(2, "news.example", empty, "")
	f.section(1, "notes.example", `<rss version="2.0"><channel><item><link>`+raw+`#backup</link></item></channel></rss>`, "RSS")
	f.section(2, "news.example", `<feed xmlns="http://www.w3.org/2005/Atom"><entry><link href="https://NOTES.example/posts/storage"/><content>Не локальная копия</content></entry></feed>`, "Atom")
	f.inbox.Items = []store.Discovery{{ID: 1, Decision: "new", URL: raw, Supported: true, Feeds: []store.DiscoveryOrigin{
		{LibrarySubscription: store.LibrarySubscription{ID: 11, Name: "Блог"}}, {LibrarySubscription: store.LibrarySubscription{ID: 12, Name: "Агрегатор"}},
	}}}
	f.contains(f.get("/inbox", 200), "Блог", "Агрегатор", "notes.example", "/inbox/1/save")
	f.expect("decision:save add add")
	f.post("/inbox/1/save", url.Values{"decision": {"new"}})
	if loc := f.post("/articles", url.Values{"url": {raw + "#again"}}); loc != f.path() {
		t.Fatal(loc)
	}
	w := f.request("POST", "/api/v1/articles", "text/uri-list", strings.NewReader(raw), 200)
	f.contains(w.Body.String(), `"existing":1`, string(f.card.ID))
	f.ms += 7000
	f.imageURL = "https://media1.tenor.com/m/demo/matrix-upload.gif"
	const tail = "проверка восстановления"
	f.body = `<link rel="canonical" href="/posts/storage"><article><h1>Копии</h1><p>Хранение резервных копий на том же диске не поможет при его поломке. Важно сохранить ещё одну копию на другом носителе.</p><h2>Проверка</h2><center><img src="` + f.imageURL + `"></center><pre><code class="language-go"><span>if</span> a &lt; b {
    check()
}</code></pre><p>Чтобы заранее заметить повреждение данных, разверните архив в отдельном каталоге. В конце работы нужна проверка восстановления.</p></article>`
	f.expect("queue:process " + illustratedJob)
	f.job("process")
	f.once(true)
	f.show(7, "auto", f.raw, f.markdown, f.meta)
	f.work.JobID, f.work.ImagesOnly = 32, true
	f.expect("queue:images claim images cached finish")
	f.job("images")
	f.once(true)
	f.open()
	f.work.JobID, f.work.ImagesOnly, f.work.LocalOnly = 33, false, true
	f.expect("queue:rebuild claim source checkpoint markdown publish")
	f.job("rebuild")
	f.once(true)
	if string(f.markdown) != f.get(f.path()+"/files/md", 200) {
		t.Fatal("пересборка изменила Markdown")
	}
	f.contains(f.readCopy(tail), "<pre", "<code", "a &lt; b {\n    check()\n}")
	f.contains(string(f.markdown), "```go\nif a < b {\n    check()\n}\n```")
	f.findPhrase(tail)
}
