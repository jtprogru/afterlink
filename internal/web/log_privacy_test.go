package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jtprogru/afterlink/internal/feeds"
	"github.com/jtprogru/afterlink/internal/httpclient"
	"github.com/jtprogru/afterlink/internal/logging"
	"github.com/jtprogru/afterlink/internal/search"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

type privacyTransport struct{}

func (privacyTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	status := 200
	if r.URL.Host == "private2.example" {
		status = 403
	}
	const rss = `<rss version="2.0"><channel><item><title>privateXML</title><link>/privateLink</link><guid>privateGUID-privateQuery</guid></item></channel></rss>`
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": {"application/rss+xml"}, "Etag": {`"privateValidator"`}},
		Body:       io.NopCloser(strings.NewReader(rss)),
	}, nil
}

func TestWebLogPrivacy(t *testing.T) {
	levels := []string{"DEBUG", "INFO", "WARN", "ERROR"}
	for _, format := range []string{"text", "json"} {
		for i, level := range levels {
			t.Run(format+"/"+level, func(t *testing.T) {
				t.Setenv("AFTERLINK_LOG_FORMAT", format)
				t.Setenv("AFTERLINK_LOG_LEVEL", strings.ToLower(level))
				checkWebLogPrivacy(t, levels[i:])
			})
		}
	}
}

type privacyEvent map[string]any

type privacyStore struct{ *cardMock }

func (privacyStore) AddArticles(context.Context, []source.Address, int64) ([]store.ArticleAddition, error) {
	return nil, errors.New("privateDriver")
}
func (privacyStore) Find(context.Context, url.Values) (search.Results, error) {
	return search.Results{}, search.ErrMissing
}
func (privacyStore) ClaimFeed(_ context.Context, id, revision int64, _ func() time.Time, _ time.Duration, _ int) (store.FeedLease, error) {
	host := fmt.Sprintf("private%d.example", id)
	raw := "https://" + host + "/privateFeed?lang=privateQuery"
	return store.FeedLease{ID: id, Revision: revision, Token: "privateLease", URL: raw, URLDigest: feeds.Digest(raw), Host: host, Direct: true,
		Scopes: []store.FeedScope{{ID: id, Host: host, PathPrefix: "/", Priming: true}}}, nil
}
func (p privacyStore) FeedGate(store.FeedLease) httpclient.Gate { return p }
func (privacyStore) Reserve(context.Context, []string, func() int64, int64) (int64, error) {
	return 0, nil
}
func (privacyStore) Extend(context.Context, []string, int64) error { return store.ErrInvalid }
func (privacyStore) AcceptFeed(_ context.Context, f store.FeedLease, clock func() time.Time, issue store.FeedIssue) (store.FeedSummary, int64, error) {
	if f.ID != 1 || len(issue.Candidates) != 1 {
		return store.FeedSummary{}, 0, store.ErrInvalid
	}
	s := issue.Summary()
	s.Scoped, s.Baseline = true, 1
	return s, clock().Add(30 * time.Minute).UnixMilli(), nil
}
func (privacyStore) FailFeed(_ context.Context, f store.FeedLease, _ func() time.Time, reason string, blocked bool, _ int64, _ int) (int64, error) {
	if f.ID != 2 || !blocked || reason != "HTTP 403" {
		return 0, store.ErrInvalid
	}
	return 0, nil
}

func checkWebLogPrivacy(t *testing.T, enabled []string) {
	db, id, path := sampleReader(t)
	s := mockServer(t, privacyStore{db})
	cookie, csrf, _ := coreSession(t, s)
	s.mux.HandleFunc("GET /probe/{id}", func(http.ResponseWriter, *http.Request) { panic("privatePanic\n\"<&>") })
	now := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	s.client.Now = func() time.Time { return now }
	s.client.Transport = privacyTransport{}
	poll := func(n int64) *http.Request {
		r := coreRequest("POST", fmt.Sprintf("/feeds/%d/poll", n), strings.NewReader("revision=2&confirm=1&csrf="+csrf))
		r.AddCookie(cookie)
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		return r
	}
	search := coreRequest("GET", uiPrefix+"/search?q=privateSearch", nil)
	search.Header.Set("If-None-Match", `"privateETag"`)
	rawHTML := strings.Replace(cardHTML, "Пример", "privateHTML", 1)
	db.expect(cardWrite{mode: "browser", html: rawHTML}, 1, nil)
	upload := cardUpload(t, path, cookie, csrf, rawHTML, "/sources?q=privateReturn")
	add := articleRequest("text/uri-list", "https://privatearticle.example/privatePath?x=privateParam")
	add.Header.Set("Afterlink-Allow-Generic", "1")
	probe := coreRequest("GET", "/probe/privateObject?token=privateToken", nil)
	cases := []struct {
		r      *http.Request
		status int
		web    privacyEvent
		nested []privacyEvent
	}{
		{search, 200, privacyEvent{
			"level": "DEBUG", "surface": "ui_api", "route": "GET /search",
			"action": "search.run", "outcome": "responded", "reason": "index_missing",
		}, nil},
		{upload, 303, privacyEvent{
			"level": "INFO", "surface": "embedded", "route": "POST /articles/{id}/html",
			"action": "article.upload", "outcome": "published", "snapshot_id": 1.0, "mode": "browser",
		}, nil},
		{add, 500, privacyEvent{
			"level": "ERROR", "surface": "local_api", "route": "POST /api/v1/articles",
			"action": "articles.add", "outcome": "failed",
		}, nil},
		{probe, 500, privacyEvent{
			"level": "ERROR", "surface": "embedded", "route": "GET /probe/{id}",
			"action": "unknown", "outcome": "panic",
		}, nil},
		{poll(1), 303, privacyEvent{
			"level": "INFO", "surface": "embedded", "route": "POST /feeds/{id}/poll",
			"action": "feed.poll", "outcome": "responded", "feed_id": 1.0,
		}, []privacyEvent{
			{
				"level": "DEBUG", "component": "httpclient", "event": "outbound.request", "msg": "Обработка внешнего запроса завершена",
				"kind": "feed", "feed_id": 1.0, "sent": true, "temporary": false, "http_status": 200.0,
			},
			{
				"level": "INFO", "component": "feeds", "event": "feed.checked", "msg": "Выпуск обработан",
				"trigger": "manual", "feed_id": 1.0, "outcome": "accepted", "http_status": 200.0, "next_at": "2030-01-01T00:30:00Z",
				"read": 1.0, "baseline": 1.0, "duplicates": 0.0, "invalid": 0.0, "unsupported_base": 0.0, "unsupported": 0.0,
				"old": 0.0, "added": 0.0, "library": 0.0, "links": 0.0, "outside": 0.0,
			},
		}},
		{poll(2), 303, privacyEvent{
			"level": "WARN", "surface": "embedded", "route": "POST /feeds/{id}/poll",
			"action": "feed.poll", "outcome": "poll_failed", "feed_id": 2.0,
		}, []privacyEvent{
			{
				"level": "DEBUG", "component": "httpclient", "event": "outbound.request", "msg": "Обработка внешнего запроса завершена",
				"kind": "feed", "feed_id": 2.0, "sent": true, "temporary": false, "http_status": 403.0, "reason": "http_status",
			},
			{
				"level": "WARN", "component": "feeds", "event": "feed.checked", "msg": "Лента заблокирована до ручной проверки",
				"trigger": "manual", "feed_id": 2.0, "outcome": "blocked", "http_status": 403.0, "reason": "http_status", "stage": "request",
			},
		}},
	}
	var out bytes.Buffer
	logger, asJSON, err := logging.New(&out, "serve", "postgres")
	if err != nil {
		t.Fatal(err)
	}
	ctx := logging.WithLogger(t.Context(), logger)
	h := ObserveHTTP(s)
	const clientID = "aaaaaaaaaaaaaaaaaaaaaaaa"
	var wg sync.WaitGroup
	for _, tc := range cases {
		wg.Go(func() {
			r := tc.r.WithContext(ctx)
			r.Header.Set("X-Request-ID", clientID)
			r.Header.Set("Referer", "https://privateRef.example/")
			r.Header.Set("Authorization", "Bearer privateAuth")
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != tc.status {
				t.Errorf("%s: HTTP %d вместо %d", tc.web["action"], w.Code, tc.status)
			}
			maps.Copy(tc.web, privacyEvent{
				"component": "web", "event": "http.request", "msg": "Обработка запроса завершена",
				"method": r.Method, "status": float64(tc.status), "bytes_written": float64(w.Body.Len()),
			})
		})
	}
	wg.Wait()
	raw := strings.ToLower(out.String())
	for _, marker := range []string{"private", string(id[:12]), cookie.Value, csrf, "127.0.0.1", "objects/", "habrastorage.org"} {
		if strings.Contains(raw, marker) {
			t.Fatal("приватные данные в журнале")
		}
	}
	groups := make(map[string][]privacyEvent)
	validID := regexp.MustCompile(`^[0-9a-f]{24}$`)
	for line := range strings.Lines(out.String()) {
		e := parsePrivacyEvent(t, line, asJSON)
		requestID, _ := e["request_id"].(string)
		if !validID.MatchString(requestID) || requestID == clientID {
			t.Fatal("неверный request_id")
		}
		delete(e, "request_id")
		groups[requestID] = append(groups[requestID], e)
	}
	// Порядок между запросами произвольный, внутри одного итог идёт последним.
requests:
	for _, tc := range cases {
		var want []privacyEvent
		for _, e := range append(tc.nested, tc.web) {
			if !slices.Contains(enabled, e["level"].(string)) {
				continue
			}
			e["command"], e["storage"] = "serve", "postgres"
			if !asJSON {
				for key, value := range e {
					e[key] = fmt.Sprint(value)
				}
			}
			want = append(want, e)
		}
		if len(want) == 0 {
			continue
		}
		for id, got := range groups {
			if slices.EqualFunc(got, want, maps.Equal[privacyEvent, privacyEvent]) {
				delete(groups, id)
				continue requests
			}
		}
		t.Errorf("неверный набор событий или полей: %s feed_id=%v", tc.web["action"], tc.web["feed_id"])
	}
	if len(groups) != 0 {
		t.Error("лишние или несвязанные события")
	}
}

var privacyTextField = regexp.MustCompile(`^([a-z_]+)=("[^"]*"|[^" ]+)( |$)`)

func parsePrivacyEvent(t *testing.T, line string, asJSON bool) privacyEvent {
	t.Helper()
	e := privacyEvent{}
	if asJSON {
		// Unmarshal в map потерял бы повторы ключей.
		d := json.NewDecoder(strings.NewReader(line))
		if start, err := d.Token(); err != nil || start != json.Delim('{') || !json.Valid([]byte(line)) {
			t.Fatal("ожидался один JSON-объект")
		}
		for d.More() {
			key, err := d.Token()
			name, ok := key.(string)
			if _, seen := e[name]; err != nil || !ok || seen {
				t.Fatal("неверное или повторное поле JSON")
			}
			value, err := d.Token()
			if _, nested := value.(json.Delim); err != nil || nested {
				t.Fatal("ожидалось простое значение JSON")
			}
			e[name] = value
		}
	} else {
		for rest := strings.TrimSuffix(line, "\n"); rest != ""; {
			m := privacyTextField.FindStringSubmatch(rest)
			if m == nil || e[m[1]] != nil {
				t.Fatal("неверное или повторное поле текста")
			}
			e[m[1]] = strings.Trim(m[2], `"`)
			rest = rest[len(m[0]):]
		}
	}
	stamp, _ := e["time"].(string)
	if ts, err := time.Parse(time.RFC3339Nano, stamp); err != nil || ts.Location() != time.UTC {
		t.Fatal("ожидалось время UTC")
	}
	d, err := strconv.ParseUint(fmt.Sprint(e["duration_ms"]), 10, 64)
	if err != nil || asJSON && e["duration_ms"] != float64(d) {
		t.Fatal("ожидалась длительность в миллисекундах")
	}
	delete(e, "time")
	delete(e, "duration_ms")
	return e
}
