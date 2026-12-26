//go:build slice

package web

import (
	"net/http"
	"sync"

	"github.com/jtprogru/afterlink/internal/httpclient"
	"github.com/jtprogru/afterlink/internal/store"
)

// NewFeedStand разрешает только приём статей и работу с тестовыми лентами.
// Доступ к сессии сериализует сервер стенда, как и для NewReadOnly.
func NewFeedStand(library DirectLibrary, client *httpclient.Client, host string) (http.Handler, error) {
	if client == nil || client.Transport == nil {
		return nil, store.ErrInvalid
	}
	s, err := newDirect(library, client, host)
	if err != nil {
		return nil, err
	}
	s.simulated = true
	return s.routes()
}

// NewIntake exposes only the dashboard for CSRF and intake actions for storage tests.
func NewIntake(reader Reader, intake Intake, host string) (http.Handler, error) {
	if intake == nil {
		return nil, store.ErrInvalid
	}
	s, err := newServer(reader, host)
	if err != nil {
		return nil, err
	}
	s.intake = intake
	s.mux.HandleFunc("GET /{$}", s.dashboard)
	s.intakeRoutes(s.mux)
	// На стенде все запросы этого обработчика используют одну сессию pgx.
	var mu sync.Mutex
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		s.ServeHTTP(w, r)
	}), nil
}
