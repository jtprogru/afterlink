//go:build slice

package main

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestCommands(t *testing.T) {
	for _, args := range []string{"", "serve --worker", "poll", "feeds poll --data-dir /tmp", "status", "export feeds --output /a"} {
		if run(t.Context(), strings.Fields(args)) != 2 {
			t.Error(args)
		}
	}
}

func TestSyntheticDelivery(t *testing.T) {
	d := new(delivery)
	for _, tc := range []struct {
		path   string
		status int
		want   string
	}{
		{"/blog/123", 200, `<a title="RSS" href="/rss/123">`},
		{"/blog/123/*", 404, ""},
		{"/blog/123/", 404, ""},
		{"/blog/123?token=hidden", 404, ""},
		{"/rss/123?token=hidden", 200, "<channel>"},
		{"/rss/123?token=hidden", 200, "/articles/123/"},
		{"/atom/123", 200, "<feed"},
		{"/archive/123?token=hidden", 200, "<link>https://habr.com/ru/articles/123/</link><pubDate>Sat, 01 Jan 2000 00:00:00 GMT</pubDate>"},
		{"/denied", 403, ""},
		{"/other", 404, ""},
	} {
		req, _ := http.NewRequest("GET", "https://demo.example"+tc.path, nil)
		if tc.want == "/articles/123/" {
			req.Header.Set("If-None-Match", `"baseline"`)
		}
		r, err := d.RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		if r.StatusCode != tc.status {
			t.Errorf("%s: HTTP %d, ожидался %d", tc.path, r.StatusCode, tc.status)
		}
		if tc.path == "/blog/123" && !strings.HasPrefix(r.Header.Get("Content-Type"), "text/html") {
			t.Error("ожидалась HTML-страница блога")
		}
		data, err := io.ReadAll(r.Body)
		_ = r.Body.Close()
		if err != nil || !strings.Contains(string(data), tc.want) || strings.Contains(string(data), "hidden") {
			t.Fatal("неверный выпуск", err)
		}
	}
}
