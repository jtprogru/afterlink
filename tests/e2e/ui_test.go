//go:build e2e

package e2e

import (
	"bufio"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jtprogru/afterlink/internal/httpclient"
	"github.com/jtprogru/afterlink/internal/web"
)

// TestUIStandalone живёт только пока родитель держит stdin открытым.
func TestUIStandalone(t *testing.T) {
	if os.Getenv("AFTERLINK_UI_PORT") == "" {
		t.Skip("используйте make e2e или make ui-demo")
	}
	slog.SetDefault(slog.New(slog.DiscardHandler))
	kind, live := strings.CutPrefix(os.Getenv("AFTERLINK_E2E_LIBRARY"), "live-")
	var library *browserLibrary
	if kind != "subscriptions" && kind != "intake" {
		library = newBrowserLibrary(t, kind)
	}
	// Перезапуск меняет HTTP-сервер и секрет сессии, но не ответы хранилища.
	addr := "127.0.0.1:0"
	commands := bufio.NewScanner(os.Stdin)
	for {
		ln, err := net.Listen("tcp4", addr)
		check(t, err)
		addr = ln.Addr().String()
		var handler http.Handler
		switch kind {
		case "intake":
			handler = intakeHandler(t, addr)
		case "subscriptions":
			handler, err = web.NewInstalled(&subscriptionScenario{}, &httpclient.Client{}, addr, false)
		default:
			client := &httpclient.Client{Now: func() time.Time { return library.now }, Policy: httpclient.DefaultPolicy()}
			if live {
				handler, err = web.NewLiveScenario(library, client, addr)
			} else {
				handler, err = web.NewInstalled(library, client, addr, false)
			}
		}
		check(t, err)
		var mu sync.Mutex
		var stopped bool
		serve := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			defer mu.Unlock()
			if stopped {
				return
			}
			if library != nil {
				library.post = ""
				if r.Method == http.MethodPost {
					library.post = strings.TrimPrefix(r.URL.Path, "/api/ui/v1")
				}
			}
			var obs web.RequestObservation
			handler.ServeHTTP(w, r.WithContext(web.WithObservation(r.Context(), &obs)))
			if obs.Outcome == "panic" {
				t.Error("непредусмотренный вызов", r.Method, r.URL.Path)
			}
		})
		server := http.Server{Handler: serve, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 60 * time.Second}
		done := make(chan error, 1)
		go func() { done <- server.Serve(ln) }()
		fmt.Println("API http://" + addr)
		restart := commands.Scan()
		// Shutdown ждёт и спекулятивные соединения Chromium без единого запроса.
		check(t, server.Close())
		mu.Lock()
		stopped = true
		mu.Unlock()
		if err := <-done; err != http.ErrServerClosed {
			t.Fatal(err)
		}
		if !restart {
			check(t, commands.Err())
			return
		}
		if commands.Text() != "restart" || kind != "empty" {
			t.Fatal("неожиданная команда")
		}
	}
}
