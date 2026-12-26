//go:build slice

// Command direct exercises the PostgreSQL adapters on a disposable installation.
package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jtprogru/afterlink/internal/feeds"
	"github.com/jtprogru/afterlink/internal/httpclient"
	"github.com/jtprogru/afterlink/internal/pgconfig"
	"github.com/jtprogru/afterlink/internal/postgres"
	"github.com/jtprogru/afterlink/internal/web"
	"github.com/jtprogru/afterlink/tests/storage/internal/fixture"
)

// Никакой передачи в сетевой транспорт. Версия выпуска определяется условием GET.
type delivery struct{ now time.Time }

var demoBlog = regexp.MustCompile(`^https://demo\.example/blog/([1-9][0-9]{0,8})$`)
var demoPath = regexp.MustCompile(`^/(rss|atom)/([1-9][0-9]{0,8})$`)
var demoArchive = regexp.MustCompile(`^/archive/([1-9][0-9]{0,8})$`)

func (d *delivery) RoundTrip(req *http.Request) (*http.Response, error) {
	d.now = d.now.Add(10 * time.Second)
	h := make(http.Header)
	var body string
	code := http.StatusNotFound
	if req.URL.Host == "demo.example" && req.Method == "GET" {
		if req.URL.Path == "/denied" {
			code = http.StatusForbidden
		}
		if match := demoBlog.FindStringSubmatch(req.URL.String()); match != nil {
			code = 200
			h.Set("Content-Type", "text/html; charset=utf-8")
			body = fmt.Sprintf(`<!doctype html><a title="RSS" href="/rss/%s"><svg></svg></a>`, match[1])
		} else if match := demoArchive.FindStringSubmatch(req.URL.Path); match != nil {
			code = 200
			h.Set("Content-Type", "application/xml")
			body = fmt.Sprintf(`<rss version="2.0"><channel><item><title>Статья %[1]s</title><link>https://habr.com/ru/articles/%[1]s/</link><pubDate>Sat, 01 Jan 2000 00:00:00 GMT</pubDate></item></channel></rss>`, match[1])
		} else if match := demoPath.FindStringSubmatch(req.URL.Path); match != nil {
			code = 200
			h.Set("Content-Type", "application/xml")
			h.Set("ETag", `"baseline"`)
			var entry string
			switch req.Header.Get("If-None-Match") {
			case `"published"`:
				code = 304
				h.Set("ETag", `"published"`)
			case `"baseline"`:
				h.Set("ETag", `"published"`)
				if match[1] == "rss" {
					entry = fmt.Sprintf(`<item><title>Статья %s</title><link>https://habr.com/ru/articles/%s/</link></item>`, match[2], match[2])
				} else {
					entry = fmt.Sprintf(`<entry><title>Статья %s</title><link href="https://habr.com/ru/articles/%s/"/></entry>`, match[2], match[2])
				}
			}
			if code == 200 {
				if match[1] == "rss" {
					body = `<rss version="2.0"><channel>` + entry + `</channel></rss>`
				} else {
					body = `<feed xmlns="http://www.w3.org/2005/Atom">` + entry + `</feed>`
				}
			}
		}
	}
	return &http.Response{StatusCode: code, Header: h, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func run(ctx context.Context, args []string) int {
	poll := len(args) == 2 && args[0] == "feeds" && args[1] == "poll"
	if !poll && (len(args) != 1 || args[0] != "serve") {
		return 2
	}
	cfg, bucket, err := pgconfig.Config("afterlink", true)
	if err != nil {
		return 2
	}
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return 1
	}
	defer func() { _ = conn.Close(context.Background()) }()
	l, err := postgres.Open(ctx, conn, bucket)
	if err != nil {
		return 1
	}
	d := &delivery{now: time.Date(2040, 1, 1, 0, 0, 0, 0, time.UTC)}
	client := &httpclient.Client{Transport: d, Policy: httpclient.DefaultPolicy(), Now: func() time.Time { return d.now }}
	if poll {
		err = feeds.PollDue(ctx, l, client, os.Stdout)
	} else {
		err = fixture.Serve(ctx, func(host string) (http.Handler, error) { return web.NewFeedStand(l, client, host) })
	}
	if err != nil {
		return 1
	}
	return 0
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:])
	stop()
	if code != 0 {
		fmt.Fprintln(os.Stderr, "Не удалось выполнить команду одноразового стенда. Используйте make help.")
	}
	os.Exit(code)
}
