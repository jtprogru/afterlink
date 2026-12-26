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
	_, db := coreServer(t)
	s, err := NewIntake(localReader{db}, db, coreHost)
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

	location := coreResponse(t, s, post("/articles", form), 303).Header().Get("Location")
	w := coreResponse(t, s, articleRequest("text/uri-list", raw+"\nhttps://habr.com/ru/articles/43/"), 200)
	var report articleReport
	if err := json.Unmarshal(w.Body.Bytes(), &report); err != nil || report.Existing != 1 || report.Added != 1 || len(report.Results) != 2 || location != "/articles/"+string(report.Results[0].ID) {
		t.Fatal(location, report, err)
	}

	a, err := source.Resolve("https://habr.com/ru/articles/44/")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Writer.Exec(`INSERT INTO discoveries(identity,url,first_seen_at,last_seen_at) VALUES(?,?,1,1)`, store.ArticleIdentity(a), a.URL); err != nil {
		t.Fatal(err)
	}
	coreResponse(t, s, post("/inbox/1/skip", "decision=new"), 303)
	coreResponse(t, s, post("/inbox/1/save", "decision=new"), 409)
	coreResponse(t, s, post("/inbox/1/restore", "decision=skipped"), 303)
	coreResponse(t, s, post("/inbox/1/save", "decision=new"), 303)
	var id string
	if err := db.DB.QueryRow(`SELECT article_id FROM discoveries WHERE decision='saved'`).Scan(&id); err != nil || id != string(a.ArticleID()) {
		t.Fatal(id, err)
	}
}
