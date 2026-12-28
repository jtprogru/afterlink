//go:build slice

package web

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

func TestIntake(t *testing.T) {
	db := &intakeSpy{t: t}
	s, err := NewIntake(&catalogReader{}, db, coreHost)
	if err != nil {
		t.Fatal(err)
	}
	body := coreResponse(t, s, coreRequest("GET", "/", nil), 200).Body.String()
	if !strings.Contains(body, `id="theme"`) || strings.Contains(body, "Только чтение") {
		t.Fatal("неверный режим обзора")
	}
	cookie, csrf, _ := coreSession(t, s)
	post := func(path, fields string) *http.Request {
		r := coreRequest("POST", path, strings.NewReader("csrf="+csrf+"&"+fields))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.AddCookie(cookie)
		return r
	}
	for _, path := range []string{"/catalog", "/healthz", "/inbox", "/sources"} {
		coreResponse(t, s, coreRequest("GET", path, nil), 404)
	}
	for _, path := range []string{"/theme", "/inbox/1/delete", "/sources", "/feeds/1/poll", "/articles/1/jobs"} {
		coreResponse(t, s, post(path, "theme=dark&return=/"), 404)
	}
	const raw = "https://habr.com/ru/articles/42/"
	form := "url=" + url.QueryEscape(raw)
	r := post("/articles", form)
	r.Host = "elsewhere.invalid"
	coreResponse(t, s, r, 400)
	r = post("/articles", form)
	r.Header.Set("Origin", "https://elsewhere.invalid")
	coreResponse(t, s, r, 403)
	r = articleRequest("text/uri-list", raw)
	r.Header.Set("Origin", "http://"+coreHost)
	coreResponse(t, s, r, 403)
	coreResponse(t, s, post("/articles", form+"&csrf=other"), 403)
	coreResponse(t, s, post("/articles", "url=invalid"), 422)
	coreResponse(t, s, post("/inbox/1/save", "decision=new&return=//example.org"), 422)
	coreResponse(t, s, post("/inbox/0/save", "decision=new"), 422)

	a, err := source.Resolve(raw)
	if err != nil {
		t.Fatal(err)
	}
	b, err := source.Resolve("https://habr.com/ru/articles/43/")
	if err != nil {
		t.Fatal(err)
	}
	db.expect([]source.Address{a}, true)
	location := coreResponse(t, s, post("/articles", form), 303).Header().Get("Location")
	db.expect([]source.Address{a, b}, false, true)
	w := coreResponse(t, s, articleRequest("text/uri-list", raw+"\n"+b.URL), 200)
	var report articleReport
	if err := json.Unmarshal(w.Body.Bytes(), &report); err != nil || report.Existing != 1 || report.Added != 1 || len(report.Results) != 2 || location != "/articles/"+string(report.Results[0].ID) {
		t.Fatal(location, report, err)
	}

	db.decisions = []discoveryDecision{{1, "new", "skip", nil}, {1, "new", "save", store.ErrConflict}, {1, "skipped", "restore", nil}, {1, "new", "save", nil}}
	coreResponse(t, s, post("/inbox/1/skip", "decision=new"), 303)
	coreResponse(t, s, post("/inbox/1/save", "decision=new"), 409)
	coreResponse(t, s, post("/inbox/1/restore", "decision=skipped"), 303)
	coreResponse(t, s, post("/inbox/1/save", "decision=new"), 303)
	if db.want != nil || len(db.decisions) != 0 {
		t.Fatal("пропущена запись")
	}
}
