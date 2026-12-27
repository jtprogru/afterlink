package web

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/jtprogru/afterlink/internal/feeds"
	"github.com/jtprogru/afterlink/internal/search"
	"github.com/jtprogru/afterlink/internal/store"
	"github.com/jtprogru/afterlink/internal/worker"
)

func actionResult(t *testing.T, s *Server, r *http.Request, status int) *RequestObservation {
	t.Helper()
	o := new(RequestObservation)
	coreResponse(t, s, r.WithContext(WithObservation(r.Context(), o)), status)
	return o
}

func actionPost(t *testing.T, s *Server, cookie *http.Cookie, csrf string) func(string, string, int) *RequestObservation {
	t.Helper()
	return func(path, fields string, status int) *RequestObservation {
		t.Helper()
		r := coreRequest("POST", path, strings.NewReader("csrf="+csrf+"&"+fields))
		r.AddCookie(cookie)
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		return actionResult(t, s, r, status)
	}
}

func TestActionArticles(t *testing.T) {
	s, db := coreServer(t)
	cookie, csrf, _ := coreSession(t, s)
	post := actionPost(t, s, cookie, csrf)
	check := func(o *RequestObservation, outcome string, added, existing, rejected int) {
		t.Helper()
		if o.Outcome != outcome || o.Added == nil || *o.Added != added || o.Existing == nil || *o.Existing != existing || o.Rejected == nil || *o.Rejected != rejected {
			t.Errorf("ожидалось %s (%d/%d/%d), получено %+v", outcome, added, existing, rejected, o)
		}
	}
	const first = "https://habr.com/ru/articles/42/"
	check(post("/articles", "url="+first, 303), "added", 1, 0, 0)
	check(post("/articles", "url="+first, 303), "existing", 0, 1, 0)
	check(post("/articles", "url=private-marker", 422), "rejected", 0, 0, 1)
	check(actionResult(t, s, articleRequest("text/uri-list", first+"\nprivate-marker\nhttps://habr.com/ru/articles/43/"), 200), "partial", 1, 1, 1)
	check(actionResult(t, s, articleRequest("text/uri-list", "bad\nbad"), 422), "rejected", 0, 0, 2)
	closeTestResource(t, db)
	o := actionResult(t, s, articleRequest("text/uri-list", first), 500)
	if o.Added != nil || o.Existing != nil || o.Rejected != nil {
		t.Fatal("итог записи при ошибке", o)
	}
}

func TestActionBatch(t *testing.T) {
	s, db := coreServer(t)
	id := processingAdd(t, db, 42)
	processingAdd(t, db, 43)
	cookie, csrf, _ := coreSession(t, s)
	post := actionPost(t, s, cookie, csrf)
	body := processingGet(t, s, cookie, "/processing", "", 200).Body.String()
	expected := regexp.MustCompile(`name="expected" value="([^"]+)"`).FindStringSubmatch(body)
	if len(expected) != 2 {
		t.Fatal("нет расчёта")
	}
	fields := "mode=waiting&limit=2&expected=" + expected[1]
	if o := post("/processing/batches", fields, 303); o.BatchID != 1 || o.Size == nil || *o.Size != 2 || o.Outcome != "queued" {
		t.Error(o)
	}
	if o := post("/processing/batches", fields, 409); o.BatchID != 0 || o.Size != nil || o.Outcome == "queued" {
		t.Error("неподтверждённая партия", o)
	}
	if o := post("/processing/batches/1/pause", "", 303); o.BatchID != 1 || o.Outcome != "paused" {
		t.Error(o)
	}
	if _, err := db.Writer.Exec(`UPDATE jobs SET state='failed'; UPDATE batches SET state='done'`); err != nil {
		t.Fatal(err)
	}
	if o := post("/processing/batches", "mode=retry&retry="+string(id)+":1", 303); o.BatchID != 2 || o.Size == nil || *o.Size != 1 || o.Outcome != "queued" {
		t.Error(o)
	}
	if o := post("/processing/schedule", "period=60&zone=UTC&cap=10", 303); o.Outcome != "enabled" || o.Size != nil {
		t.Error(o)
	}
	if o := post("/processing/schedule/disable", "schedule_id=1", 303); o.Outcome != "disabled" || o.BatchID != 0 {
		t.Error(o)
	}
}

func TestActionDirectFeed(t *testing.T) {
	s, d := feedDeleteFixture(t)
	cookie, csrf, _ := coreSession(t, s)
	post := actionPost(t, s, cookie, csrf)
	const form = "feed_url=https://feed.example/private-marker"
	if o := post("/sources", form, 303); o.FeedID != 7 || o.Outcome != "existing" {
		t.Error(o)
	}
	d.inserted = true
	if o := post("/sources", form, 303); o.FeedID != 7 || o.Outcome != "created" {
		t.Error(o)
	}
	d.err = store.ErrConflict
	if o := post("/feeds/7/pause", "revision=2", 409); o.FeedID != 0 || o.Outcome == "paused" {
		t.Error(o)
	}
	d.err = feeds.ErrPollFailed
	if o := post("/feeds/7/poll", "revision=2&confirm=1", 303); o.FeedID != 7 || o.Outcome != "poll_failed" {
		t.Error(o)
	}
	d.err = nil
	if o := post("/feeds/7/poll", "revision=2&confirm=1", 303); o.FeedID != 7 || o.Outcome != "" {
		t.Error("отложенная проверка не означает приём выпуска", o)
	}
	const path = "/feeds/7/delete"
	if o := actionResult(t, s, coreRequest("GET", path, nil), 200); o.FeedID != 7 || o.Outcome == "deleted" {
		t.Error(o)
	}
	token := feedDeleteFormToken(t, processingGet(t, s, cookie, path, "", 200).Body.String())
	d.deleteErr = store.ErrCommitUnknown
	if o := post(path, "confirm=1&token="+token, 500); o.Outcome == "deleted" || o.Reason != "commit_unknown" {
		t.Error(o)
	}
	d.deleteErr = nil
	if o := post(path, "confirm=1&token="+token, 303); o.FeedID != 7 || o.Outcome != "deleted" {
		t.Error(o)
	}
}

type firstPollFailure struct{ *directFeedSpy }

func (firstPollFailure) CreateFeed(context.Context, string, string, int, *int64) (int64, bool, error) {
	return 7, true, nil
}

func TestActionFirstPoll(t *testing.T) {
	d := &directFeedSpy{err: feeds.ErrPollFailed}
	s := directFeedServer(t, d)
	s.direct = firstPollFailure{d}
	s.client.Transport = &blogTransport{status: 200, body: `<a title="RSS" href="/developers/blog.rss">RSS</a>`}
	cookie, csrf, _ := coreSession(t, s)
	post := actionPost(t, s, cookie, csrf)
	if o := post("/sources/discover", "blog_url=https://www.toptal.com/developers/blog", 200); o.Results == nil || *o.Results != 1 {
		t.Error(o)
	}
	const form = "start=1&feed_url=https://feed.example/rss"
	if o := post("/sources", form, 303); o.FeedID != 7 || o.Outcome != "created" || o.Reason != "poll_failed" {
		t.Error(o)
	}
	d.err = store.ErrDatabase
	if o := post("/sources", form, 303); o.FeedID != 7 || o.Outcome != "created" || o.Reason != "poll_unconfirmed" {
		t.Error(o)
	}
}

func TestActionSourceAndInbox(t *testing.T) {
	s, db := coreServer(t)
	cookie, csrf, _ := coreSession(t, s)
	post := actionPost(t, s, cookie, csrf)
	if o := post("/sources", "name=Example&home_url=https://habr.com/&host=habr.com&path_prefix=/ru/&feed_url=https://feed.example/rss", 303); o.Outcome != "created" || o.FeedID != 0 {
		t.Error(o)
	}
	if o := post("/subscriptions/1/enable", "revision=1", 303); o.FeedID != 0 || o.Outcome != "enabled" {
		t.Error("номер подписки не является номером ленты", o)
	}
	if o := post("/feeds/1/interval", "revision=2&interval_minutes=40", 303); o.FeedID != 1 || o.Outcome != "updated" {
		t.Error(o)
	}
	if _, err := db.Writer.Exec(`INSERT INTO discoveries(identity,url,first_seen_at,last_seen_at) VALUES('url:https://notes.example/entry','https://notes.example/entry',1,1);
		INSERT INTO feed_keys VALUES(1,'guid:post','post'); INSERT INTO discovery_origins VALUES(1,1,1,'guid:post',1,1)`); err != nil {
		t.Fatal(err)
	}
	if o := actionResult(t, s, coreRequest("GET", uiPrefix+"/inbox", nil), 200); o.Results == nil || *o.Results != 1 {
		t.Error(o)
	}
	if o := post("/inbox/1/save", "decision=new", 303); o.Outcome != "saved" || o.Added != nil || o.Existing != nil {
		t.Error(o)
	}
}

func TestActionSearch(t *testing.T) {
	s, db, id, path := cardFixture(t)
	get := func(path string, status int) *RequestObservation {
		t.Helper()
		return actionResult(t, s, coreRequest("GET", path, nil), status)
	}
	const query = "/search?q=marker"
	if o := get(query, 200); o.Results != nil || o.Reason != "index_missing" {
		t.Error("нет индекса, а не пустой результат", o)
	}
	cookie, csrf, _ := coreSession(t, s)
	raw := `<article data-article-id="42"><h1>Пример</h1><div id="post-content-body"><p>marker</p></div></article>`
	coreResponse(t, s, cardUpload(t, path, cookie, csrf, raw, ""), 303)
	if _, err := worker.New(db, s.client).Once(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := search.Rebuild(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	if o := get(uiPrefix+query, 200); o.Results == nil || *o.Results != 1 {
		t.Error(o)
	}
	if o := get("/search?q=nothing", 200); o.Results == nil || *o.Results != 0 {
		t.Error(o)
	}
	sn, err := store.GetSnapshot(t.Context(), db.DB, id, 0)
	if err != nil {
		t.Fatal(err)
	}
	fragment := fmt.Sprintf("/search/%s/%d/blocks/1?version=", id, sn.ID)
	if o := get(fragment+search.MapVersion, 200); o.SnapshotID != sn.ID {
		t.Error(o)
	}
	if o := get(uiPrefix+fragment+"old", 409); o.SnapshotID != 0 || o.Reason != "snapshot_changed" {
		t.Error(o)
	}
	if err := os.WriteFile(filepath.Join(db.Dir, sn.MD.Key), []byte("broken"), 0600); err != nil {
		t.Fatal(err)
	}
	if o := get(fragment+search.MapVersion, 409); o.SnapshotID != 0 || o.Reason != "artifact_damaged" {
		t.Error(o)
	}
}
