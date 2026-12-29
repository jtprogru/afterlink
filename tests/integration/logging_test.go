//go:build slice && !pgapp

package integration_test

import (
	"bytes"
	"fmt"
	"image"
	"image/png"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/jtprogru/afterlink/internal/logging"
	"github.com/jtprogru/afterlink/internal/web"
	"github.com/jtprogru/afterlink/internal/worker"
)

func TestSQLiteLoggingVolume(t *testing.T) {
	t.Setenv("AFTERLINK_LOG_FORMAT", "text")
	for _, level := range []string{"info", "debug"} {
		t.Run(level, func(t *testing.T) {
			t.Setenv("AFTERLINK_LOG_LEVEL", level)
			f := install(t)
			const jobs = 10
			var picture bytes.Buffer
			check(t, png.Encode(&picture, image.NewGray(image.Rect(0, 0, 1, 1))))
			for i := range jobs {
				id := fmt.Sprint(41 + i)
				raw := "https://habr.com/ru/articles/" + id + "/"
				src := "https://habrastorage.org/files/" + id + ".png"
				f.post("/articles", url.Values{"url": {raw}})
				f.pending = append(f.pending,
					response{url: raw, status: 200, mime: "text/html", body: page(id, "Статья "+id, "Текст для чтения", src)},
					response{url: src, status: 200, mime: "image/png", body: picture.String()})
			}
			ctx := t.Context()
			p, err := f.Processing(ctx, jobs, f.ms.Load())
			check(t, err)
			batch, err := f.StartBatch(ctx, jobs, p.Preview.Fingerprint, f.ms.Load())
			check(t, err)
			w := worker.New(f.Store, f.client)
			var out bytes.Buffer
			logger, _, err := logging.New(&out, "serve", "sqlite")
			check(t, err)
			ctx = logging.WithLogger(ctx, logger)
			h := web.ObserveHTTP(f.handler)
			f.handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				h.ServeHTTP(w, r.WithContext(ctx))
			})
			report := func(label string, start time.Time) {
				t.Logf("%s: %v, строк=%d, байт=%d", label, time.Since(start), bytes.Count(out.Bytes(), []byte{'\n'}), out.Len())
				out.Reset()
			}

			start := time.Now()
			for range jobs {
				_, err := w.Once(ctx)
				check(t, err)
				f.ms.Add(10000)
			}
			report("Партия 10 заданий", start)
			f.consumed()
			f.expect(`SELECT count(*)=? FROM jobs WHERE batch_id=? AND state='succeeded'`, jobs, batch)

			start = time.Now()
			for range 100 {
				f.contains(f.get(bCard+"/read", 200), "Текст для чтения")
			}
			report("100 чтений", start)
		})
	}
}
