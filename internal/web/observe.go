package web

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/jtprogru/afterlink/internal/logging"
)

// RequestObservation belongs to one request, including its cloned UI request.
type RequestObservation struct {
	JobID, BatchID, FeedID, SnapshotID       int64
	Added, Existing, Rejected, Results, Size *int
	Mode, Format, Outcome, Reason            string
	Wait                                     *time.Duration
	surface, route, action                   string
}

type observationKey struct{}

func WithObservation(ctx context.Context, o *RequestObservation) context.Context {
	return context.WithValue(ctx, observationKey{}, o)
}
func ObservationFrom(ctx context.Context) *RequestObservation {
	o, _ := ctx.Value(observationKey{}).(*RequestObservation)
	return o
}
func observation(r *http.Request) *RequestObservation {
	if o := ObservationFrom(r.Context()); o != nil {
		return o
	}
	return &RequestObservation{}
}

// Only inspect the pattern assigned by our mux, never the incoming path.
func (s *Server) dispatch(w http.ResponseWriter, r *http.Request) {
	defer func() {
		if o := ObservationFrom(r.Context()); o != nil && r.Pattern != "" {
			o.route = r.Pattern
			o.action = routeAction(r.Pattern)
		}
	}()
	s.mux.ServeHTTP(w, r)
}

func routeAction(pattern string) string {
	switch pattern {
	case "GET /{$}":
		return "dashboard.view"
	case "GET /catalog":
		return "catalog.view"
	case "GET /collection":
		return "collection.view"
	case "GET /articles/{id}":
		return "article.view"
	case "POST /articles", "POST " + articlesAPIPath:
		return "articles.add"
	case "POST /articles/{id}/jobs":
		return "article.enqueue"
	case "POST /articles/{id}/html":
		return "article.upload"
	case "POST /articles/{id}/delete":
		return "article.delete"
	case "GET /articles/{id}/read", "GET /articles/{id}/snapshots/{snapshot_id}/read":
		return "article.read"
	case "GET /articles/{id}/files/{fmt}", "GET /articles/{id}/snapshots/{snapshot_id}/files/{fmt}":
		return "article.download"
	case "GET /articles/{id}/assets/{name}", "GET /articles/{id}/snapshots/{snapshot_id}/assets/{name}":
		return "article.asset"
	case "GET /search":
		return "search.run"
	case "GET /search/{article}/{snapshot}/blocks/{number}":
		return "search.fragment"
	case "GET /inbox":
		return "inbox.view"
	case "GET /processing":
		return "processing.view"
	case "POST /processing/batches":
		return "batch.start"
	case "POST /processing/schedule", "POST /processing/schedule/disable":
		return "schedule.update"
	case "POST /sources/discover":
		return "feed.discover"
	case "POST /feeds/{id}/poll", "POST /sources/feeds/{id}/poll":
		return "feed.poll"
	case "POST /feeds/{id}/import":
		return "feed.import"
	case "GET /feeds/{id}/delete":
		return "feed.delete_preview"
	case "POST /feeds/{id}/delete":
		return "feed.delete"
	case "GET /healthz":
		return "health.check"
	case "GET /favicon.ico", "GET /apple-touch-icon.png", "GET /apple-touch-icon-precomposed.png":
		return "static.get"
	}
	switch {
	case strings.HasPrefix(pattern, "GET /static/"):
		return "static.get"
	case strings.HasPrefix(pattern, "POST /inbox/{id}/"):
		return "inbox.update"
	case strings.HasPrefix(pattern, "POST /processing/batches/{id}/"):
		return "batch.control"
	case strings.HasPrefix(pattern, "POST /feeds/{id}/"), strings.HasPrefix(pattern, "POST /subscriptions/{id}/"), strings.HasPrefix(pattern, "POST /sources"):
		return "feed.update"
	}
	return "unknown"
}

// MaxBytesReader checks a private method on net/http's original writer.
func bodyWriter(w http.ResponseWriter) http.ResponseWriter {
	if rw, ok := w.(*responseLog); ok {
		return rw.Unwrap()
	}
	return w
}

type responseLog struct {
	http.ResponseWriter
	status, bytes int
	failed        bool
}

func (w *responseLog) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func (w *responseLog) WriteHeader(status int) {
	w.ResponseWriter.WriteHeader(status)
	if w.status == 0 && (status >= 200 || status == 101) {
		w.status = status
	}
}
func (w *responseLog) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = 200
	}
	n, err := w.ResponseWriter.Write(b)
	w.bytes += n
	w.failed = w.failed || err != nil || n != len(b)
	return n, err
}

type requestLimits struct {
	mu       sync.Mutex
	failures map[string]failureWindow
}
type failureWindow struct {
	at      time.Time
	skipped int
}

// Only fixed protection reasons and health failures share a window.
func (l *requestLimits) limit(o *RequestObservation, status int) (int, bool) {
	key := o.Reason
	switch key {
	case "host", "origin", "csrf", "remote":
	default:
		if o.surface != "health" || status != 200 && status != 503 || o.Outcome == "panic" {
			return 0, true
		}
		key = "health"
	}
	now := time.Now()
	l.mu.Lock()
	defer l.mu.Unlock()
	last := l.failures[key]
	if key == "health" && status < 400 {
		if last.at.IsZero() {
			return 0, false
		}
		delete(l.failures, key)
		o.Outcome = "recovered"
		return last.skipped, true
	}
	if now.Sub(last.at) < time.Minute {
		last.skipped++
		l.failures[key] = last
		return 0, false
	}
	l.failures[key] = failureWindow{at: now}
	return last.skipped, true
}

// ObserveHTTP is the single owner of the HTTP result, outside any session wait.
func ObserveHTTP(next http.Handler) http.Handler {
	limits := requestLimits{failures: make(map[string]failureWindow)}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		o := &RequestObservation{surface: "embedded", route: "unmatched", action: "unknown"}
		switch {
		case r.URL.Path == articlesAPIPath:
			o.surface = "local_api"
		case strings.HasPrefix(r.URL.Path, uiPrefix+"/"):
			o.surface = "ui_api"
		case r.URL.Path == "/healthz":
			o.surface = "health"
		}
		var id [12]byte
		rand.Read(id[:])
		logger := logging.From(r.Context()).With("request_id", hex.EncodeToString(id[:]))
		ctx := WithObservation(logging.WithLogger(r.Context(), logger), o)
		rw := &responseLog{ResponseWriter: w}
		defer func() {
			if rw.status == 0 && o.Outcome != "client_cancelled" {
				rw.status = 200
			}
			if rw.failed {
				if o.Outcome == "served" || o.Outcome == "" {
					o.Outcome = "write_failed"
				}
				o.emit(ctx, r, rw, time.Since(start), 0)
				return
			}
			if skipped, ok := limits.limit(o, rw.status); ok {
				o.emit(ctx, r, rw, time.Since(start), skipped)
			}
		}()
		next.ServeHTTP(rw, r.WithContext(ctx))
	})
}

func (o *RequestObservation) emit(ctx context.Context, r *http.Request, w *responseLog, d time.Duration, skipped int) {
	method := r.Method
	switch method {
	case "GET", "HEAD", "POST":
	default:
		method = "other"
	}
	level := slog.LevelInfo
	switch {
	case o.Outcome == "panic" || o.Outcome == "cleanup_pending" || o.Reason == "cleanup_pending" || o.Reason == "artifact_damaged":
		level = slog.LevelError
	case w.status >= 500 && o.Reason != "busy":
		level = slog.LevelError
	case w.failed || w.status == 429 || o.Reason == "busy" || o.Reason == "host" || o.Reason == "origin" || o.Reason == "csrf" || o.Reason == "remote" || o.Outcome == "poll_failed" || o.Reason == "poll_failed" || o.Reason == "poll_unconfirmed":
		level = slog.LevelWarn
	case d >= 2*time.Second && o.action != "feed.poll" && o.action != "feed.import" && o.action != "article.upload":
		level = slog.LevelWarn
	case w.status >= 400 || o.Outcome == "recovered" || o.Outcome == "client_cancelled":
	case w.status == 304 || method == "HEAD" || method == "GET" && r.Header.Get("If-None-Match") != "" || o.action == "article.asset" || o.action == "ui.bootstrap" || o.action == "static.get":
		level = slog.LevelDebug
	}
	l := logging.From(ctx)
	if !l.Enabled(ctx, level) {
		return
	}
	if o.Outcome == "" || o.Outcome == "served" && w.status >= 300 {
		switch {
		case w.status >= 500:
			o.Outcome = "failed"
		case w.status >= 400:
			o.Outcome = "rejected"
		case w.status == 304:
			o.Outcome = "not_modified"
		default:
			o.Outcome = "responded"
		}
	}
	attrs := []slog.Attr{slog.String("component", "web"), slog.String("event", "http.request"), slog.String("method", method), slog.String("surface", o.surface), slog.String("route", o.route), slog.String("action", o.action), slog.String("outcome", o.Outcome), slog.Int64("duration_ms", d.Milliseconds()), slog.Int("bytes_written", w.bytes)}
	if w.failed {
		attrs = append(attrs, slog.Bool("write_failed", true))
	}
	if w.status != 0 {
		attrs = append(attrs, slog.Int("status", w.status))
	}
	if o.Wait != nil {
		attrs = append(attrs, slog.Int64("wait_ms", o.Wait.Milliseconds()))
	}
	if skipped != 0 {
		attrs = append(attrs, slog.Int("suppressed", skipped))
	}
	for _, a := range []slog.Attr{slog.String("reason", o.Reason), slog.String("format", o.Format), slog.String("mode", o.Mode)} {
		if a.Value.String() != "" {
			attrs = append(attrs, a)
		}
	}
	for _, a := range []slog.Attr{slog.Int64("job_id", o.JobID), slog.Int64("batch_id", o.BatchID), slog.Int64("feed_id", o.FeedID), slog.Int64("snapshot_id", o.SnapshotID)} {
		if a.Value.Int64() > 0 {
			attrs = append(attrs, a)
		}
	}
	for _, p := range []struct {
		k string
		n *int
	}{{"added", o.Added}, {"existing", o.Existing}, {"rejected", o.Rejected}, {"results", o.Results}, {"size", o.Size}} {
		if p.n != nil {
			attrs = append(attrs, slog.Int(p.k, *p.n))
		}
	}
	msg := "Обработка запроса завершена"
	if o.Outcome == "cleanup_pending" || o.Reason == "cleanup_pending" {
		msg = "Ссылка удалена, нужна очистка файлов. Не повторяйте удаление"
	}
	l.LogAttrs(ctx, level, msg, attrs...)
}
