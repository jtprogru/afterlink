package web

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/jtprogru/afterlink/internal/feeds"
	"github.com/jtprogru/afterlink/internal/search"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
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
	s, db := intakeServer(t)
	cookie, csrf, _ := coreSession(t, s)
	post := actionPost(t, s, cookie, csrf)
	check := func(o *RequestObservation, outcome string, added, existing, rejected int) {
		t.Helper()
		if o.Outcome != outcome || o.Added == nil || *o.Added != added || o.Existing == nil || *o.Existing != existing || o.Rejected == nil || *o.Rejected != rejected {
			t.Errorf("ожидалось %s (%d/%d/%d), получено %+v", outcome, added, existing, rejected, o)
		}
	}
	const first = "https://habr.com/ru/articles/42/"
	a, err := source.Resolve(first)
	if err != nil {
		t.Fatal(err)
	}
	b, err := source.Resolve("https://habr.com/ru/articles/43/")
	if err != nil {
		t.Fatal(err)
	}
	db.expect([]source.Address{a}, true)
	check(post("/articles", "url="+first, 303), "added", 1, 0, 0)
	db.expect([]source.Address{a}, false)
	check(post("/articles", "url="+first, 303), "existing", 0, 1, 0)
	check(post("/articles", "url=private-marker", 422), "rejected", 0, 0, 1)
	db.expect([]source.Address{a, b}, false, true)
	check(actionResult(t, s, articleRequest("text/uri-list", first+"\nprivate-marker\n"+b.URL), 200), "partial", 1, 1, 1)
	check(actionResult(t, s, articleRequest("text/uri-list", "bad\nbad"), 422), "rejected", 0, 0, 2)
	db.err = store.ErrDatabase
	db.expect([]source.Address{a}, false)
	o := actionResult(t, s, articleRequest("text/uri-list", first), 500)
	if o.Added != nil || o.Existing != nil || o.Rejected != nil {
		t.Fatal("итог записи при ошибке", o)
	}
}

func TestActionBatch(t *testing.T) {
	s, db := processingServer(t)
	id := processingArticle(1).ArticleID
	db.page.Preview = store.BatchPreview{Count: 2, Requests: 2, Fingerprint: processingDigest}
	cookie, csrf, _ := coreSession(t, s)
	post := actionPost(t, s, cookie, csrf)
	body := processingGet(t, s, cookie, "/processing", "", 200).Body.String()
	expected := regexp.MustCompile(`name="expected" value="([^"]+)"`).FindStringSubmatch(body)
	if len(expected) != 2 {
		t.Fatal("нет расчёта")
	}
	fields := "mode=waiting&limit=2&expected=" + expected[1]
	db.expect(processingWrite{start: 2}, 1, nil)
	if o := post("/processing/batches", fields, 303); o.BatchID != 1 || o.Size == nil || *o.Size != 2 || o.Outcome != "queued" {
		t.Error(o)
	}
	db.limit = 2
	db.page.Preview = store.BatchPreview{}
	db.expect(processingWrite{start: 2}, 0, store.ErrConflict)
	if o := post("/processing/batches", fields, 409); o.BatchID != 0 || o.Size != nil || o.Outcome == "queued" {
		t.Error("неподтверждённая партия", o)
	}
	db.expect(processingWrite{batch: 1, action: "pause"}, 0, nil)
	if o := post("/processing/batches/1/pause", "", 303); o.BatchID != 1 || o.Outcome != "paused" {
		t.Error(o)
	}
	db.expect(processingWrite{retry: processingRetries{id: 1}}, 2, nil)
	if o := post("/processing/batches", "mode=retry&retry="+string(id)+":1", 303); o.BatchID != 2 || o.Size == nil || *o.Size != 1 || o.Outcome != "queued" {
		t.Error(o)
	}
	db.expect(processingWrite{enable: store.Schedule{Period: 60, Zone: "UTC", Cap: 10}}, 0, nil)
	if o := post("/processing/schedule", "period=60&zone=UTC&cap=10", 303); o.Outcome != "enabled" || o.Size != nil {
		t.Error(o)
	}
	db.expect(processingWrite{disable: 1}, 0, nil)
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
	s, db := sectionServer(t)
	db.changes = []subscriptionChange{{revision: 1, action: "enable"}}
	cookie, csrf, _ := coreSession(t, s)
	post := actionPost(t, s, cookie, csrf)
	if o := post("/sources", "name=Example&home_url=https://habr.com/&host=habr.com&path_prefix=/ru/&feed_url=https://feed.example/rss", 303); o.Outcome != "created" || o.FeedID != 0 {
		t.Error(o)
	}
	if o := post("/subscriptions/1/enable", "revision=1", 303); o.FeedID != 0 || o.Outcome != "enabled" {
		t.Error("номер подписки не является номером ленты", o)
	}
	if o := post("/feeds/1/interval", "revision=3&interval_minutes=40", 303); o.FeedID != 1 || o.Outcome != "updated" || db.interval != 40 {
		t.Error(o)
	}
	db.page.Items = []store.Discovery{{ID: 1, URL: "https://notes.example/entry", Decision: "new"}}
	db.decisions = []discoveryDecision{{id: 1, expected: "new", action: "save"}}
	if o := actionResult(t, s, coreRequest("GET", uiPrefix+"/inbox", nil), 200); o.Results == nil || *o.Results != 1 {
		t.Error(o)
	}
	if o := post("/inbox/1/save", "decision=new", 303); o.Outcome != "saved" || o.Added != nil || o.Existing != nil {
		t.Error(o)
	}
}

func TestActionSearch(t *testing.T) {
	s, m, id := searchServer(t)
	get := func(path string, status int) *RequestObservation {
		t.Helper()
		return actionResult(t, s, coreRequest("GET", path, nil), status)
	}
	const query = "/search?q=marker"
	for path, status := range map[string]int{query: 503, uiPrefix + query: 200} {
		m.expectFind(path, search.Results{}, search.ErrMissing)
		if o := get(path, status); o.Results != nil || o.Reason != "index_missing" {
			t.Error("нет индекса, а не пустой результат", o)
		}
	}
	e := search.Evidence{ID: id, SnapshotID: 7, Text: "marker"}
	m.expectFind(query, search.Results{Hits: []search.Hit{{ID: id, SnapshotID: e.SnapshotID, BlockNo: 1}}}, nil)
	if o := get(uiPrefix+query, 200); o.Results == nil || *o.Results != 1 {
		t.Error(o)
	}
	m.expectFind("/search?q=nothing", search.Results{}, nil)
	if o := get("/search?q=nothing", 200); o.Results == nil || *o.Results != 0 {
		t.Error(o)
	}
	fragment := fmt.Sprintf("/search/%s/%d/blocks/1?version=", id, e.SnapshotID)
	m.expectFragment(e, 1, search.MapVersion, nil)
	if o := get(fragment+search.MapVersion, 200); o.SnapshotID != e.SnapshotID {
		t.Error(o)
	}
	m.expectFragment(e, 1, "old", search.ErrChanged)
	if o := get(uiPrefix+fragment+"old", 409); o.SnapshotID != 0 || o.Reason != "snapshot_changed" {
		t.Error(o)
	}
	m.expectFragment(e, 1, search.MapVersion, search.ErrFile)
	if o := get(fragment+search.MapVersion, 409); o.SnapshotID != 0 || o.Reason != "artifact_damaged" {
		t.Error(o)
	}
}
