//go:build e2e

package web

import (
	"net/http"

	"github.com/jtprogru/afterlink/internal/httpclient"
)

// NewLiveScenario включает автообновление страниц для e2e. В установке live есть только в обработке.
func NewLiveScenario(library AppStore, client *httpclient.Client, host string) (http.Handler, error) {
	s, err := newDirect(library, client, host)
	if err != nil {
		return nil, err
	}
	s.direct = nil
	s.processing, s.actions = library, library
	return s.routes()
}
