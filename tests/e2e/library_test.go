//go:build e2e

package e2e

import (
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jtprogru/afterlink/internal/feeds"
	"github.com/jtprogru/afterlink/internal/httpclient"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
	"github.com/jtprogru/afterlink/internal/worker"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// Only the browser harness supplies a fresh parent. Never open an existing library.
func TestSyntheticLibrary(t *testing.T) {
	parent := os.Getenv("AFTERLINK_E2E_PARENT")
	if parent == "" {
		t.Skip("используйте Playwright")
	}
	tmp, err := filepath.EvalSymlinks(os.TempDir())
	check(t, err)
	if filepath.Dir(parent) != tmp || !strings.HasPrefix(filepath.Base(parent), "afterlink-e2e-") {
		t.Fatal("нужен новый временный каталог")
	}
	dir := filepath.Join(parent, "new library")
	check(t, os.Mkdir(dir, 0700))
	ctx := t.Context()
	check(t, store.Init(ctx, dir))
	s, err := store.Open(ctx, dir, false)
	check(t, err)
	defer func() { check(t, s.Close()) }()
	switch os.Getenv("AFTERLINK_E2E_LIBRARY") {
	case "large":
		for start := 1; start <= 5000; start += 500 {
			check(t, s.Write(ctx, func(tx *sql.Tx) error {
				for i := start; i < start+500; i++ {
					a, err := source.Resolve(articleURL(i))
					if err != nil {
						return err
					}
					m := source.Metadata{Title: fmt.Sprintf("Материал %d", i), Author: fmt.Sprintf("Группа %d", i%10)}
					if _, _, err = store.AddArticleTx(ctx, tx, a, "manual", m, int64(i)); err != nil {
						return err
					}
				}
				return nil
			}))
		}
	case "corpus":
		publish(t, s)
	default:
		t.Fatal("неизвестный набор")
	}
}

func articleURL(n int) string { return fmt.Sprintf("https://habr.com/ru/articles/%d/", n) }

const imageURL = "https://habrastorage.org/files/scheme.png"
const feedURL = "https://long-feed-host-for-responsive-layout-in-both-themes.example/rss/?fl=ru"

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func publish(t *testing.T, s *store.Store) {
	ctx := t.Context()
	now := time.Now().Add(-time.Hour)
	client := &httpclient.Client{Store: s, Policy: httpclient.DefaultPolicy(), Now: func() time.Time { return now }}
	// Each synthetic GET is consumed exactly once, in order, without opening a socket.
	type reply struct {
		url, mime, body string
		status          int
	}
	var replies []reply
	client.Transport = transport(func(r *http.Request) (*http.Response, error) {
		if len(replies) == 0 || r.Method != "GET" || r.URL.String() != replies[0].url {
			t.Errorf("неожиданный запрос: %s", r.URL)
			return nil, fmt.Errorf("неожиданный запрос")
		}
		a := replies[0]
		replies = replies[1:]
		now = now.Add(8 * time.Second)
		h := http.Header{"Content-Type": {a.mime}}
		if a.status == 429 {
			h.Set("Retry-After", "600")
		}
		return &http.Response{StatusCode: a.status, Header: h, Body: io.NopCloser(strings.NewReader(a.body)), ContentLength: int64(len(a.body))}, nil
	})
	png, err := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII=")
	check(t, err)
	w := worker.New(s, client)
	for n := 1; n <= 22; n++ {
		a, err := source.Resolve(articleURL(n))
		check(t, err)
		id, _, err := s.AddArticle(ctx, a, now.UnixMilli())
		check(t, err)
		_, err = s.Enqueue(ctx, id, "process", 0, 0, now.UnixMilli())
		check(t, err)
		if n <= 11 {
			replies = append(replies, reply{a.URL, "text/html", articleHTML(n), 200})
			if n == 1 {
				replies = append(replies, reply{imageURL, "image/png", string(png), 200})
			}
		} else {
			replies = append(replies, reply{a.URL, "text/plain", "", 403})
		}
		_, err = w.Once(ctx)
		check(t, err)
	}
	_, err = feeds.CreateSource(ctx, s, store.SourceInput{Name: "Инфраструктура", HomeURL: "https://habr.com/ru/", Host: "habr.com", PathPrefix: "/ru/", FeedURL: feedURL, IntervalMinutes: 5}, now.UnixMilli())
	check(t, err)
	var revision int64
	check(t, s.DB.QueryRowContext(ctx, "SELECT revision FROM feeds").Scan(&revision))
	check(t, s.ChangeSubscription(ctx, 1, revision, "enable", now.UnixMilli()))
	items := ""
	for _, n := range []int{1, 31, 32} {
		items += fmt.Sprintf(`<item><title>Статья %d %s</title><link>%s</link></item>`, n, strings.Repeat("Тест", 32), articleURL(n))
	}
	for _, body := range []string{"", items} {
		replies = append(replies, reply{feedURL, "application/rss+xml", `<rss version="2.0"><channel>` + body + `</channel></rss>`, 200})
		check(t, feeds.PollDue(ctx, s, client, io.Discard))
		now = now.Add(5 * time.Minute)
	}
	now = time.Now()
	replies = append(replies, reply{feedURL, "text/plain", "", 429})
	if err := feeds.PollDue(ctx, s, client, io.Discard); !errors.Is(err, feeds.ErrPollFailed) {
		t.Fatalf("ожидалась ошибка HTTP 429, получено: %v", err)
	}
	var limits int
	check(t, s.DB.QueryRowContext(ctx, "SELECT count(*) FROM http_limits WHERE reason='rate_limit'").Scan(&limits))
	if limits == 0 || len(replies) != 0 {
		t.Fatal("не выполнена проверка HTTP 429")
	}
}

func articleHTML(n int) string {
	extra := ""
	if n == 1 {
		extra = `<p>CI/CD error_budget</p><pre><code>` + strings.Repeat("print(42)", 45) + `</code></pre>
<table><tr>` + strings.Repeat(`<td>1234567890</td>`, 24) + `</tr></table>
<img src="` + imageURL + `" alt="Схема" srcset="https://outside.invalid/x">
<iframe src="https://outside.invalid/"></iframe><script>fetch('https://outside.invalid/')</script>`
	} else {
		extra = `<p>CI CD error budget</p>`
	}
	return fmt.Sprintf(`<article data-article-id="%d"><h1>Проверка API %02d %s %s</h1>
<a class="tm-user-info__username">%s</a><a class="tm-hubs-list__link">C++ &amp; Go</a>
<time datetime="2020-05-01T10:00:00Z"></time><div id="post-content-body">
<h2>Проверка результата</h2><p onclick="alert(1)">Синтетическая публикация: свежесть данных.</p>%s
</div></article>`, n, n, strings.Repeat("Заголовок", 16), strings.Repeat("Technical", 16), strings.Repeat("Автор", 30), extra)
}
