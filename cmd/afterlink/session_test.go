//go:build pgapp

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jtprogru/afterlink/internal/logging"
	"github.com/jtprogru/afterlink/internal/store"
	"github.com/jtprogru/afterlink/internal/web"
)

type observedLibrary struct{ web.Reader }

func (observedLibrary) Library(ctx context.Context) (store.Library, error) {
	logging.From(ctx).Info("Проверка", "event", "inner")
	return store.Library{}, nil
}

func TestSessionUI(t *testing.T) {
	t.Setenv("AFTERLINK_UI_PORT", "")
	const host = "127.0.0.1:8123"
	s, err := web.NewReadOnly(observedLibrary{}, host)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	ctx := logging.WithLogger(t.Context(), slog.New(slog.NewJSONHandler(&out, nil)))
	h := web.ObserveHTTP(sessionHandler(ctx, s, time.Second))
	r := httptest.NewRequestWithContext(ctx, "GET", "/api/ui/v1/dashboard", nil)
	r.Host, r.RemoteAddr = host, "127.0.0.1:4567"
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	var inner, final map[string]any
	dec := json.NewDecoder(&out)
	if w.Code != 200 || dec.Decode(&inner) != nil || dec.Decode(&final) != nil || final["request_id"] == nil || inner["request_id"] != final["request_id"] || final["route"] != "GET /{$}" || final["surface"] != "ui_api" || final["wait_ms"] == nil {
		t.Fatal("потеряно наблюдение UI", w.Code)
	}
}

func TestObservedSession(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var out bytes.Buffer
		root := logging.WithLogger(t.Context(), slog.New(slog.NewJSONHandler(&out, nil)))
		browser, cancel := context.WithCancel(root)
		defer cancel()
		entered := make(chan struct{})
		release := make(chan struct{})
		done := make(chan struct{})
		h := web.ObserveHTTP(sessionHandler(root, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			close(entered)
			<-release
			if r.Context().Err() != nil || web.ObservationFrom(r.Context()) == nil {
				t.Error("потерян контекст сессии")
			}
			logging.From(r.Context()).Info("Проверка", "event", "inner")
		}), 3*time.Second))
		send := func(ctx context.Context) {
			h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(ctx, "GET", "/api/ui/v1/catalog", nil))
		}
		go func() { send(browser); close(done) }()
		<-entered
		cancel()
		send(browser)
		go func() { time.Sleep(time.Second); close(release) }()
		<-done
		service, stop := context.WithCancel(root)
		cancelled := sessionHandler(service, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			stop()
			if r.Context().Err() != context.Canceled {
				t.Error("запрос не получил отмену сервиса")
			}
		}), time.Minute)
		cancelled.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(root, "GET", "/", nil))
		stop()
		// Check the timeout while a different request holds the connection.
		hold := make(chan struct{})
		slow := web.ObserveHTTP(sessionHandler(root, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			<-r.Context().Done()
			<-hold
		}), time.Second))
		go slow.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(root, "GET", "/", nil))
		synctest.Wait()
		slow.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(root, "GET", "/", nil))
		close(hold)
		synctest.Wait()
		var id string
		for line := range strings.Lines(out.String()) {
			var v map[string]any
			if json.Unmarshal([]byte(line), &v) != nil {
				t.Fatal("invalid JSON")
			}
			if v["event"] == "inner" {
				id = v["request_id"].(string)
			}
			if v["outcome"] == "client_cancelled" && v["status"] != nil {
				t.Fatal("ложный статус")
			}
		}
		if id == "" || strings.Count(out.String(), id) != 2 || !strings.Contains(out.String(), "client_cancelled") || strings.Count(out.String(), `"status":503`) != 1 {
			t.Fatal("нарушена связь событий")
		}
	})
}
