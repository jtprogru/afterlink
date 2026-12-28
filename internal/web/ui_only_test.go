//go:build uiapi

package web

import "testing"

func TestUIOnly(t *testing.T) {
	t.Setenv("AFTERLINK_UI_PORT", "18000")
	s := mockServer(t, &emptyApp{})
	if s.pages != nil {
		t.Fatal("embedded templates")
	}
	for _, path := range []string{"/", "/catalog", "/static/ui.js", "/api/ui/v1/bootstrap", "/api/ui/v1/dashboard", "/healthz"} {
		direct := coreRequest("GET", path, nil)
		direct.Header.Set("X-Forwarded-Host", s.publicHost)
		code := 400
		if path == "/healthz" {
			code = 200
		}
		coreResponse(t, s, direct, code)
		proxy := coreRequest("GET", path, nil)
		proxy.Host = "127.0.0.1:18000"
		code = 404
		if path == "/healthz" || path == "/api/ui/v1/bootstrap" || path == "/api/ui/v1/dashboard" {
			code = 200
		}
		coreResponse(t, s, proxy, code)
	}
}
