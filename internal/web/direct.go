//go:build pgapp || slice

package web

import (
	"net/http"

	"github.com/jtprogru/afterlink/internal/httpclient"
	"github.com/jtprogru/afterlink/internal/store"
)

type DirectLibrary interface {
	Reader
	inboxReader
	Intake
	DirectFeeds
}

type appStore interface {
	DirectLibrary
	processingStore
	cardActions
}

// NewDirect обслуживает одноразовый стенд с настоящими запросами к издателям.
func NewDirect(library appStore, client *httpclient.Client, host string, workerEnabled bool) (http.Handler, error) {
	return newDirectApp(library, client, host, workerEnabled, false)
}

// NewInstalled обслуживает постоянную установку Docker Compose.
func NewInstalled(library appStore, client *httpclient.Client, host string, workerEnabled bool) (http.Handler, error) {
	return newDirectApp(library, client, host, workerEnabled, true)
}

// Доступ к закреплённой сессии сериализует вызывающий код.
func newDirectApp(library appStore, client *httpclient.Client, host string, workerEnabled, installed bool) (http.Handler, error) {
	if client == nil || client.Transport != nil {
		return nil, store.ErrInvalid
	}
	s, err := newDirect(library, client, host)
	if err != nil {
		return nil, err
	}
	s.processing, s.actions = library, library
	s.workerEnabled, s.installed = workerEnabled, installed
	return s.routes()
}

func newDirect(library DirectLibrary, client *httpclient.Client, host string) (*Server, error) {
	s, err := newServer(library, host)
	if err != nil {
		return nil, err
	}
	s.direct, s.intake, s.client = library, library, client
	if client.Now != nil {
		s.now = client.Now
	}
	return s, nil
}
