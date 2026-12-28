package web

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jtprogru/afterlink/internal/logging"
)

func TestObservedRoutes(t *testing.T) {
	s := mockServer(t, &emptyApp{})
	var out bytes.Buffer
	ctx := logging.WithLogger(t.Context(), slog.New(slog.NewJSONHandler(&out, nil)))
	h := ObserveHTTP(s)
	for range 100 {
		coreResponse(t, h, coreRequest("GET", "/healthz", nil).WithContext(ctx), 200)
	}
	for _, path := range []string{"/static/ui.js", uiPrefix + "/bootstrap"} {
		coreResponse(t, h, coreRequest("GET", path, nil).WithContext(ctx), 200)
	}
	if out.Len() != 0 {
		t.Fatal("технический запрос на INFO")
	}
	for _, tc := range []struct {
		method, path, action, surface, route string
		status                               int
	}{
		{"GET", "/catalog", "catalog.view", "embedded", "GET /catalog", 200},
		{"GET", uiPrefix + "/catalog", "catalog.view", "ui_api", "GET /catalog", 200},
		{"GET", "/search?q=secret", "search.run", "embedded", "GET /search", 200},
		{"TRACE", "/secret", "unknown", "embedded", "unmatched", 404},
		{"GET", "/articles/secret", "article.view", "embedded", "GET /articles/{id}", 404},
	} {
		r := coreRequest(tc.method, tc.path, nil).WithContext(ctx)
		r.Header.Set("X-Request-ID", "secret")
		w := coreResponse(t, h, r, tc.status)
		var m map[string]any
		if json.Unmarshal(out.Bytes(), &m) != nil || strings.Contains(out.String(), "secret") || m["event"] != "http.request" || m["action"] != tc.action || m["route"] != tc.route || m["surface"] != tc.surface || m["bytes_written"] != float64(w.Body.Len()) || m["request_id"] == nil || tc.method == "TRACE" && m["method"] != "other" {
			t.Fatalf("неверный итог %s", tc.action)
		}
		out.Reset()
	}
}

func TestObserveBoundary(t *testing.T) {
	s := mockServer(t, &emptyApp{})
	var out bytes.Buffer
	ctx := logging.WithLogger(t.Context(), slog.New(slog.NewJSONHandler(&out, nil)))
	h := ObserveHTTP(s)
	for _, reason := range []string{"host", "origin", "csrf"} {
		for range 3 {
			r := coreRequest("POST", "/articles", strings.NewReader("secret")).WithContext(ctx)
			status := 403
			switch reason {
			case "host":
				r.Host = "secret"
				status = 400
			case "origin":
				r.Header.Set("Origin", "https://secret")
			}
			coreResponse(t, h, r, status)
		}
		var m map[string]any
		if json.Unmarshal(out.Bytes(), &m) != nil || m["reason"] != reason || m["level"] != "WARN" || m["route"] != "unmatched" || strings.Contains(out.String(), "secret") {
			t.Fatal(reason)
		}
		out.Reset()
	}
	r := articleRequest("text/uri-list", strings.Repeat("secret", 200000))
	r.ContentLength = -1
	coreResponse(t, h, r.WithContext(ctx), 413)
	if !strings.Contains(out.String(), `"surface":"local_api"`) || !strings.Contains(out.String(), `"status":413`) || strings.Contains(out.String(), "secret") {
		t.Fatal("неверный итог API")
	}
}

func TestObserveLimits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var out bytes.Buffer
		ctx := logging.WithLogger(t.Context(), slog.New(slog.NewJSONHandler(&out, nil)))
		status := 404
		h := ObserveHTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(status) }))
		send := func() { h.ServeHTTP(httptest.NewRecorder(), coreRequest("GET", "/healthz", nil).WithContext(ctx)) }
		send()
		out.Reset()
		status = 503
		for range 10 {
			send()
		}
		time.Sleep(time.Minute)
		send()
		status = 200
		send()
		send()
		if strings.Count(out.String(), "http.request") != 3 || !strings.Contains(out.String(), `"suppressed":9`) || !strings.Contains(out.String(), "recovered") {
			t.Fatal("ограничение health")
		}
		out.Reset()
		status = 304
		for range 100 {
			h.ServeHTTP(httptest.NewRecorder(), coreRequest("GET", "/catalog", nil).WithContext(ctx))
		}
		if out.Len() != 0 {
			t.Fatal("лишние 304")
		}
	})
}

type failedResponse struct{ *httptest.ResponseRecorder }

func (failedResponse) Write([]byte) (int, error) { return 1, io.ErrClosedPipe }

func TestObserveFinalStatus(t *testing.T) {
	for _, tc := range []struct {
		status                int
		outcome, reason, want string
	}{{500, "served", "", "failed"}, {304, "served", "", "not_modified"}, {303, "created", "poll_failed", "WARN"}, {429, "", "", "WARN"}} {
		var out bytes.Buffer
		ctx := logging.WithLogger(t.Context(), slog.New(slog.NewJSONHandler(&out, &slog.HandlerOptions{Level: slog.LevelDebug})))
		h := ObserveHTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			o := observation(r)
			o.Outcome, o.Reason = tc.outcome, tc.reason
			w.WriteHeader(tc.status)
		}))
		h.ServeHTTP(httptest.NewRecorder(), coreRequest("GET", "/", nil).WithContext(ctx))
		if !strings.Contains(out.String(), tc.want) {
			t.Error(tc)
		}
	}
}

func TestObserveBrokenClient(t *testing.T) {
	for _, tc := range []struct {
		status         int
		outcome, level string
	}{{200, "queued", "WARN"}, {500, "failed", "ERROR"}, {503, "cleanup_pending", "ERROR"}} {
		var out bytes.Buffer
		ctx := logging.WithLogger(t.Context(), slog.New(slog.NewJSONHandler(&out, nil)))
		h := ObserveHTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			observation(r).Outcome = tc.outcome
			w.WriteHeader(tc.status)
			_, _ = w.Write([]byte("secret"))
		}))
		h.ServeHTTP(failedResponse{httptest.NewRecorder()}, coreRequest("POST", "/", nil).WithContext(ctx))
		var m map[string]any
		if json.Unmarshal(out.Bytes(), &m) != nil || m["write_failed"] != true || m["level"] != tc.level || m["outcome"] != tc.outcome {
			t.Error(tc)
		}
	}
}

func TestObservePartial(t *testing.T) {
	s := mockServer(t, &emptyApp{})
	s.mux.HandleFunc("GET /broken", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(202)
		_, _ = w.Write([]byte("secret"))
		panic("secret")
	})
	var out bytes.Buffer
	ctx := logging.WithLogger(context.Background(), slog.New(slog.NewJSONHandler(&out, nil)))
	h := ObserveHTTP(s)
	h.ServeHTTP(httptest.NewRecorder(), coreRequest("GET", "/broken", nil).WithContext(ctx))
	h.ServeHTTP(failedResponse{httptest.NewRecorder()}, coreRequest("GET", "/static/ui.js", nil).WithContext(ctx))
	if strings.Contains(out.String(), "secret") || !strings.Contains(out.String(), `"status":202`) || !strings.Contains(out.String(), `"outcome":"panic"`) || !strings.Contains(out.String(), `"bytes_written":1`) || !strings.Contains(out.String(), "write_failed") {
		t.Fatal("неверный итог частичной выдачи")
	}
}
