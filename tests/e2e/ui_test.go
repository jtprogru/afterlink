//go:build e2e

package e2e

import (
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jtprogru/afterlink/internal/httpclient"
	"github.com/jtprogru/afterlink/internal/search"
	"github.com/jtprogru/afterlink/internal/store"
	"github.com/jtprogru/afterlink/internal/web"
)

// TestUIStandalone живёт только пока запущена одноразовая демонстрация.
func TestUIStandalone(t *testing.T) {
	if os.Getenv("AFTERLINK_UI_PORT") == "" {
		t.Skip("используйте make ui-demo")
	}
	slog.SetDefault(slog.New(slog.DiscardHandler))
	port := "0"
	if web.UIMode() == "embedded" {
		port = os.Getenv("AFTERLINK_UI_PORT")
	}
	ln, err := net.Listen("tcp4", "127.0.0.1:"+port)
	check(t, err)
	defer func() { _ = ln.Close() }()
	var handler http.Handler
	switch os.Getenv("AFTERLINK_E2E_LIBRARY") {
	case "intake":
		handler = intakeHandler(t, ln.Addr().String())
	case "subscriptions":
		handler, err = web.NewInstalled(&subscriptionScenario{}, &httpclient.Client{}, ln.Addr().String(), false)
		check(t, err)
	default:
		handler = libraryHandler(t, ln.Addr().String())
	}
	fmt.Println("API http://" + ln.Addr().String())
	server := http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 60 * time.Second}
	// Родитель держит канал открытым до завершения демо, в том числе при аварии Node.
	go func() {
		_, _ = io.Copy(io.Discard, os.Stdin)
		_ = server.Close()
	}()
	if err := server.Serve(ln); err != http.ErrServerClosed {
		t.Fatal(err)
	}
}

func libraryHandler(t *testing.T, host string) http.Handler {
	TestSyntheticLibrary(t)
	db, err := store.Open(t.Context(), filepath.Join(os.Getenv("AFTERLINK_E2E_PARENT"), "new library"), false)
	check(t, err)
	t.Cleanup(func() { check(t, db.Close()) })
	_, err = search.Rebuild(t.Context(), db)
	check(t, err)
	client := &httpclient.Client{Store: db, Policy: httpclient.DefaultPolicy(), Transport: transport(func(*http.Request) (*http.Response, error) {
		return nil, fmt.Errorf("внешняя сеть отключена")
	})}
	if os.Getenv("AFTERLINK_E2E_FREEZE_TIME") == "1" {
		// Остаток паузы HTTP 429 входит в ETag истории обработки.
		now := time.Now()
		client.Now = func() time.Time { return now }
	}
	handler, err := web.New(db, client, host)
	check(t, err)
	return handler
}
