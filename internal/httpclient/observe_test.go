package httpclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jtprogru/afterlink/internal/logging"
	"github.com/jtprogru/afterlink/internal/store"
)

func TestGetOutboundRequest(t *testing.T) {
	unknown := errors.New("secret")
	for _, tc := range []struct {
		name, kind      string
		status          int
		gateErr         error
		wantErr         error
		reason          string
		sent, temporary bool
	}{
		{"page", "html", 200, nil, nil, "", true, false},
		{"redirect", "html", 302, nil, nil, "", true, false},
		{"forbidden", "img", 403, nil, nil, "http_status", true, false},
		{"rate limit", "feed", 429, nil, nil, "rate_limit", true, true},
		{"unavailable", "blog", 503, nil, nil, "http_status", true, true},
		{"bad response", "feed", 200, nil, ErrResponse, "response", true, false},
		{"transport", "html", 0, nil, ErrTransport, "transport", true, true},
		{"invalid kind", "secret", 0, nil, ErrUnsafe, "unsafe", false, false},
		{"waiting", "html", 0, nil, nil, "waiting_gate", false, false},
		{"lost", "html", 0, fmt.Errorf("secret: %w", store.ErrLease), store.ErrLease, "lease_lost", false, false},
		{"cancelled", "html", 0, context.Canceled, context.Canceled, "cancelled", false, false},
		{"unknown", "html", 0, unknown, unknown, "unknown", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			logger := slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
			ctx := logging.WithLogger(t.Context(), logger.With("request_id", "r1"))
			g := &testGate{t: t, err: tc.gateErr}
			if tc.reason == "waiting_gate" {
				g.until = 5000
			}
			r := testRequest(tc.kind)
			r.Authorize, r.Gate = nil, g
			switch tc.kind {
			case "feed":
				r.URL, r.Groups = "https://habr.com/secret?token=secret", []string{"habr.com"}
				r.Headers = http.Header{"If-None-Match": {`"secret"`}}
			case "blog":
				r.URL, r.Groups = "https://habr.com/secret", []string{"habr.com"}
			}
			calls := 0
			c := outboundClient(func(*http.Request) (*http.Response, error) {
				calls++
				if tc.status == 0 {
					return nil, errors.New("secret")
				}
				resp := response(tc.status, "text/html", "secret")
				resp.Header.Set("Location", "https://secret.example/")
				return resp, nil
			})
			out, err := c.Get(ctx, r)
			if !errors.Is(err, tc.wantErr) || out.Sent != tc.sent || out.Temporary != tc.temporary || (calls == 1) != tc.sent || calls > 1 {
				t.Fatal(out, err, calls)
			}
			var event map[string]any
			if err := json.Unmarshal(buf.Bytes(), &event); err != nil {
				t.Fatal(err, buf.String())
			}
			kind := tc.kind
			if kind == "secret" {
				kind = "unknown"
			}
			duration, timed := event["duration_ms"].(float64)
			status, hasStatus := event["http_status"].(float64)
			reason, _ := event["reason"].(string)
			if tc.gateErr != nil && event["stage"] != "reserve" {
				t.Fatal(buf.String())
			}
			if event["event"] != "outbound.request" || event["component"] != "httpclient" || event["level"] != "DEBUG" || event["request_id"] != "r1" ||
				event["kind"] != kind || event["sent"] != tc.sent || event["temporary"] != tc.temporary || !timed || duration < 0 ||
				hasStatus != (tc.status != 0) || status != float64(tc.status) || reason != tc.reason || event["next_at"] != nil ||
				strings.Contains(buf.String(), "secret") || strings.Contains(buf.String(), "habr") {
				t.Fatal(buf.String())
			}
		})
	}
}

func outboundClient(rt roundTrip) *Client {
	return &Client{Policy: DefaultPolicy(), Transport: rt, Now: func() time.Time { return time.UnixMilli(100) }, Random: func(lo, hi int64) int64 { return lo }}
}

func TestGetOutboundExtendFailure(t *testing.T) {
	for _, level := range []slog.Level{slog.LevelDebug, slog.LevelInfo} {
		var buf bytes.Buffer
		logger := slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: level}))
		ctx, cancel := context.WithCancel(logging.WithLogger(t.Context(), logger.With("job_id", 42)))
		defer cancel()
		g := &testGate{t: t}
		r := testRequest("html")
		r.Authorize, r.Gate = nil, g
		c := outboundClient(func(*http.Request) (*http.Response, error) {
			cancel()
			g.err = fmt.Errorf("secret: %w", store.ErrDatabase)
			resp := response(429, "text/plain", "secret")
			resp.Header.Set("Retry-After", "60")
			return resp, nil
		})
		out, err := c.Get(ctx, r)
		if err != g.err || !out.Sent || out.Status != 0 || out.Temporary || out.RetryAt != 0 || g.until != 60100 || g.reserves != 1 {
			t.Fatal(out, err, g)
		}
		var requests, failures int
		for line := range strings.Lines(buf.String()) {
			var e map[string]any
			if json.Unmarshal([]byte(line), &e) != nil || strings.Contains(line, "secret") || e["job_id"] != 42.0 || e["component"] != "httpclient" || e["next_at"] != nil {
				t.Fatal(line)
			}
			switch e["event"] {
			case "outbound.request":
				requests++
				if e["level"] != "DEBUG" || e["http_status"] != 429.0 || e["sent"] != true || e["temporary"] != true || e["reason"] != "rate_limit" {
					t.Fatal(line)
				}
			case "outbound.extend_failed":
				failures++
				if e["level"] != "ERROR" || e["stage"] != "extend" || e["reason"] != "database" {
					t.Fatal(line)
				}
			default:
				t.Fatal(line)
			}
		}
		if failures != 1 || level == slog.LevelInfo && requests != 0 || level == slog.LevelDebug && requests != 1 {
			t.Fatal(level, buf.String())
		}
	}
}
