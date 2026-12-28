package feeds

import (
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/jtprogru/afterlink/internal/httpclient"
	"github.com/jtprogru/afterlink/internal/logging"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

var ErrPollFailed = errors.New("не удалось проверить ленту")

// Digest вычисляет общий отпечаток адреса, идентичности или типизированного ключа.
func Digest(value string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(value)))
}

// FeedStore фиксирует результат проверки только при действующей аренде.
type FeedStore interface {
	DueFeeds(context.Context, int64) ([]int64, error)
	ClaimFeed(context.Context, int64, int64, func() time.Time, time.Duration, int) (store.FeedLease, error)
	ReleaseFeed(context.Context, store.FeedLease) error
	FailFeed(context.Context, store.FeedLease, func() time.Time, string, bool, int64, int) (int64, error)
	AcceptFeed(context.Context, store.FeedLease, func() time.Time, store.FeedIssue) (store.FeedSummary, int64, error)
}

type pollRequest struct {
	httpclient.Request
	base    *url.URL
	markers feedMarkers
	direct  bool
}

func (r pollRequest) prepareIssue(ctx context.Context, scopes []store.FeedScope, body []byte) (store.FeedIssue, error) {
	decoded, err := Decode(body)
	if err != nil {
		return store.FeedIssue{}, err
	}
	issue := store.FeedIssue{Format: decoded.Format, Read: len(decoded.Items) + decoded.Invalid, Invalid: decoded.Invalid, UnsupportedBase: decoded.UnsupportedBase}
	for _, item := range decoded.Items {
		if err := ctx.Err(); err != nil {
			return issue, err
		}
		u, err := resolveLink(r.base, item.Link)
		if err != nil || r.Gate != nil && r.markers.rejects(r.base, u) {
			issue.Invalid++
			continue
		}
		candidate := store.FeedCandidate{URL: u.String(), Meta: source.Metadata{
			Title: r.markers.clean(item.Title), Author: r.markers.clean(item.Author), PublishedAt: r.markers.clean(item.PublishedAt),
		}}
		for _, sub := range scopes {
			if matches(sub, u) {
				candidate.Matches = append(candidate.Matches, sub)
			}
		}
		if !r.direct && len(candidate.Matches) == 0 {
			issue.Outside++
			continue
		}
		addr, err := source.Resolve(candidate.URL)
		if err == nil {
			candidate.Identity = store.ArticleIdentity(addr)
			candidate.Address = addr
		} else if errors.Is(err, source.ErrUnsupported) {
			candidate.Identity = "url:" + candidate.URL
			issue.Unsupported++
		} else {
			issue.Invalid++
			continue
		}
		candidate.Digest = Digest(candidate.Identity)
		switch {
		case item.Key == "":
			candidate.Key = "link:" + candidate.Digest
		case decoded.Format == "RSS":
			candidate.Key = "guid:" + item.Key
		default:
			candidate.Key = "id:" + item.Key
		}
		issue.Candidates = append(issue.Candidates, candidate)
	}
	if issue.Read != 0 && issue.Invalid == issue.Read {
		return issue, errXML
	}
	return issue, nil
}

func feedClock(client *httpclient.Client) func() time.Time {
	if client.Now != nil {
		return client.Now
	}
	return time.Now
}

func deadline(ms int64) string { return time.UnixMilli(ms).UTC().Format(time.RFC3339Nano) }

// RunPoller проверяет сроки при запуске и раз в минуту, без параллельных обходов.
func RunPoller(ctx context.Context, s FeedStore, c *httpclient.Client) error {
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for ctx.Err() == nil {
		// Ошибки издателей уже записаны вместе со сроками повторов.
		if err := PollDue(ctx, s, c, io.Discard); err != nil && !errors.Is(err, ErrPollFailed) {
			return err
		}
		select {
		case <-ctx.Done():
		case <-tick.C:
		}
	}
	return ctx.Err()
}

func PollDue(ctx context.Context, s FeedStore, c *httpclient.Client, out io.Writer) error {
	ids, err := s.DueFeeds(ctx, feedClock(c)().UnixMilli())
	if err != nil {
		return err
	}
	counts := make(map[feedOutcome]int)
	defer func() {
		level := slog.LevelInfo
		if len(ids) == 0 {
			level = slog.LevelDebug
		}
		logging.From(ctx).Log(ctx, level, "Итоги обхода лент", "component", "feeds", "event", "feeds.cycle",
			"accepted", counts[feedAccepted], "not_modified", counts[feedNotModified], "deferred", counts[feedDeferred],
			"retry_wait", counts[feedRetryWait], "blocked", counts[feedBlocked], "stale", counts[feedStale], "failed", counts[feedFailed])
	}()
	var failed int
	for _, id := range ids {
		result, err := pollOne(ctx, s, c, id, 0, "automatic", "")
		counts[result.outcome]++
		report := result.report
		switch {
		case errors.Is(err, ErrPollFailed):
			failed++
		case errors.Is(err, store.ErrLease) || errors.Is(err, store.ErrConflict):
			report = "результат устарел"
		case err != nil:
			return err
		}
		if _, err := fmt.Fprintf(out, "Лента %d: %s\n", id, report); err != nil {
			return err
		}
	}
	if _, err := fmt.Fprintf(out, "Лент: %d; ошибок: %d\n", len(ids), failed); err != nil {
		return err
	}
	if failed > 0 {
		return ErrPollFailed
	}
	return ctx.Err()
}

type feedGateProvider interface {
	FeedGate(store.FeedLease) httpclient.Gate
}

// PollGroups перечисляет общие ограничения издателя ленты и всех активных разделов.
func PollGroups(host string, scopes []store.FeedScope) []string {
	groups := []string{Group(host)}
	for _, sub := range scopes {
		groups = append(groups, Group(sub.Host))
	}
	slices.Sort(groups)
	return slices.Compact(groups)
}

func newPollRequest(s FeedStore, f store.FeedLease) (pollRequest, error) {
	r := pollRequest{Request: httpclient.Request{Kind: "feed", URL: f.URL, Attempt: f.Attempts + 1}, direct: f.Direct}
	var err error
	if provider, ok := s.(feedGateProvider); ok {
		r.base, err = NormalizeURL(f.URL)
		if err != nil || r.base.String() != f.URL || r.base.Host != f.Host || Digest(f.URL) != f.URLDigest {
			return r, httpclient.ErrUnsafe
		}
		r.Gate = provider.FeedGate(f)
		if r.Gate == nil {
			return r, store.ErrInvalid
		}
		r.markers = markersFor(r.base)
	} else {
		r.base, err = httpclient.ValidateURL(f.URL)
		if err != nil {
			return r, err
		}
		r.Authorize = f.Authorize
	}
	r.Groups = PollGroups(r.base.Host, f.Scopes)
	if !f.NeedsFullIssue() {
		headers := make(http.Header)
		headers.Set("If-None-Match", r.markers.clean(f.ETag))
		headers.Set("If-Modified-Since", r.markers.clean(f.Modified))
		if r.Gate != nil {
			// При 304 можно оставить только валидаторы, реально отправленные клиентом.
			r.Headers = make(http.Header)
			httpclient.CopyValidators(r.Headers, headers, "If-None-Match", "If-Modified-Since")
		} else {
			r.Headers = headers
		}
	}
	return r, nil
}

func PollOne(ctx context.Context, s FeedStore, c *httpclient.Client, id, revision int64) (string, error) {
	result, err := pollOne(ctx, s, c, id, revision, "manual", "")
	return result.report, err
}

func PollDirect(ctx context.Context, s FeedStore, c *httpclient.Client, id, revision int64) (string, error) {
	result, err := pollOne(ctx, s, c, id, revision, "manual", "direct")
	return result.report, err
}

func PollSection(ctx context.Context, s FeedStore, c *httpclient.Client, id, revision int64) (string, error) {
	result, err := pollOne(ctx, s, c, id, revision, "manual", "section")
	return result.report, err
}

// ImportCurrent запрашивает полный текущий выпуск прямой подписки, даже если его ETag не изменился.
func ImportCurrent(ctx context.Context, s FeedStore, c *httpclient.Client, id, revision int64) (string, error) {
	if _, ok := s.(feedGateProvider); !ok || revision <= 0 {
		return "", store.ErrInvalid
	}
	result, err := pollOne(ctx, s, c, id, revision, "import", "direct")
	return result.report, err
}

type feedOutcome string

const (
	feedAccepted    feedOutcome = "accepted"
	feedNotModified feedOutcome = "not_modified"
	feedDeferred    feedOutcome = "deferred"
	feedRetryWait   feedOutcome = "retry_wait"
	feedBlocked     feedOutcome = "blocked"
	feedStale       feedOutcome = "stale"
	feedFailed      feedOutcome = "failed"
)

type pollResult struct {
	outcome               feedOutcome
	stage, reason, report string
	status                int
	next                  int64
	summary               store.FeedSummary
}

func (r *pollResult) finish(ctx context.Context, trigger string, elapsed time.Duration, err error) {
	level := slog.LevelInfo
	var msg string
	switch r.outcome {
	case feedAccepted:
		msg = "Выпуск обработан"
	case feedNotModified:
		msg = "Лента не изменилась"
		if trigger == "automatic" {
			level = slog.LevelDebug
		}
	case feedRetryWait:
		level, msg = slog.LevelWarn, "Назначен повтор проверки ленты"
	case feedBlocked:
		level, msg = slog.LevelWarn, "Лента заблокирована до ручной проверки"
	case feedDeferred:
		msg = "Проверка ленты отложена"
	default:
		r.outcome, r.reason = feedFailed, "unknown"
		level, msg = slog.LevelError, "Не удалось завершить проверку ленты"
		switch {
		case errors.Is(err, store.ErrLease):
			r.reason = "lease_lost"
		case errors.Is(err, store.ErrConflict):
			r.reason = "changed"
		case ctx.Err() != nil && errors.Is(err, ctx.Err()):
			r.reason = "cancelled"
		case errors.Is(err, store.ErrBinding):
			r.reason = "binding"
		case errors.Is(err, store.ErrDatabase):
			r.reason = "database"
		case errors.Is(err, store.ErrBucket):
			r.reason = "bucket"
		case errors.Is(err, store.ErrInvalid):
			r.reason = "invalid"
		case store.IsBusy(err):
			r.reason = "busy"
		}
		if r.stage != "release" {
			switch r.reason {
			case "lease_lost", "changed":
				r.outcome = feedStale
				level, msg = slog.LevelWarn, "Результат проверки устарел"
			case "cancelled":
				level, msg = slog.LevelInfo, "Проверка ленты прервана"
			}
		}
	}
	if trigger == "automatic" && (r.outcome == feedAccepted || r.outcome == feedNotModified || r.outcome == feedRetryWait || r.outcome == feedBlocked) {
		logging.Stats(ctx).FeedChecked()
	}
	log := logging.From(ctx)
	if !log.Enabled(ctx, level) {
		return
	}
	attrs := []slog.Attr{slog.String("component", "feeds"), slog.String("event", "feed.checked"), slog.String("trigger", trigger),
		slog.String("outcome", string(r.outcome)), slog.Int64("duration_ms", elapsed.Milliseconds())}
	if r.status != 0 {
		attrs = append(attrs, slog.Int("http_status", r.status))
	}
	if r.next != 0 {
		attrs = append(attrs, slog.Time("next_at", time.UnixMilli(r.next).UTC()))
	}
	if r.reason != "" {
		attrs = append(attrs, slog.String("stage", r.stage), slog.String("reason", r.reason))
	}
	if r.outcome == feedAccepted {
		s := r.summary
		attrs = append(attrs, slog.Int("read", s.Read), slog.Int("duplicates", s.Duplicates), slog.Int("invalid", s.Invalid),
			slog.Int("unsupported_base", s.UnsupportedBase), slog.Int("unsupported", s.Unsupported), slog.Int("old", s.Old),
			slog.Int("added", s.Added), slog.Int("library", s.Library), slog.Int("links", s.Links))
		if s.Scoped {
			attrs = append(attrs, slog.Int("outside", s.Outside), slog.Int("baseline", s.Baseline))
		}
	}
	log.LogAttrs(ctx, level, msg, attrs...)
}

func pollOne(ctx context.Context, s FeedStore, c *httpclient.Client, id, revision int64, trigger, kind string) (result pollResult, err error) {
	start := time.Now()
	ctx = logging.WithLogger(ctx, logging.From(ctx).With("feed_id", id))
	defer func() { result.finish(ctx, trigger, time.Since(start), err) }()
	current := trigger == "import"
	clock := feedClock(c)
	result.stage = "claim"
	f, err := s.ClaimFeed(ctx, id, revision, clock, c.Policy.Timeout+30*time.Second, c.Policy.MaxAttempts)
	if err != nil {
		return result, err
	}
	if f.Token == "" {
		result.outcome, result.next = feedDeferred, f.Until
		result.report = fmt.Sprintf("отложено до %s", deadline(f.Until))
		return result, nil
	}
	// Only a committed success/failure releases the lease itself. Clean up after cancellation or throttling too.
	released := false
	defer func() {
		if !released {
			releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
			defer cancel()
			if e := s.ReleaseFeed(releaseCtx, f); e != nil {
				result.stage, result.outcome, result.next = "release", "", 0
				err = e
			}
		}
	}()
	result.stage = "request"
	if current && !f.Direct {
		return result, store.ErrInvalid
	}
	if kind == "direct" && !f.Direct || kind == "section" && len(f.Scopes) == 0 {
		return result, store.ErrConflict
	}
	req, err := newPollRequest(s, f)
	if current {
		req.Headers = nil
	}
	var resp httpclient.Response
	if err == nil {
		resp, err = c.Get(ctx, req.Request)
	}
	// Поиск ленты на странице блога мог только что занять интервал этого хоста.
	// До первого GET допускаем одно короткое ожидание с повторной проверкой допуска.
	if err == nil && !resp.Sent && resp.Until > 0 && revision > 0 && req.Gate != nil && (f.NeedsFullIssue() || current) {
		if wait := time.UnixMilli(resp.Until).Sub(clock()); wait <= 6*time.Second {
			select {
			case <-ctx.Done():
				return result, ctx.Err()
			case <-time.After(wait):
				resp, err = c.Get(ctx, req.Request)
			}
		}
	}
	result.status = resp.Status
	if ctx.Err() != nil && !resp.Temporary {
		return result, ctx.Err()
	}
	if resp.Until > 0 && resp.Status == 0 && err == nil {
		result.outcome, result.next = feedDeferred, resp.Until
		result.report = fmt.Sprintf("пауза HTTP до %s", deadline(resp.Until))
		return result, nil
	}
	var reason string
	var blocked bool
	switch {
	case resp.Temporary && resp.Status != 0:
		result.reason = "http_status"
		reason = fmt.Sprintf("HTTP %d", resp.Status)
	case errors.Is(err, httpclient.ErrUnsafe):
		result.reason = "unsafe"
		reason = "небезопасный адрес или соединение"
		blocked = true
	case errors.Is(err, httpclient.ErrTransport):
		result.reason = "transport"
		reason = "ошибка сети"
	case errors.Is(err, httpclient.ErrResponse):
		result.reason = "response"
		reason = "недопустимый ответ"
	case err != nil:
		return result, err
	case resp.Status == 200 || resp.Status == 304:
		result.stage = "decode"
		var issue store.FeedIssue
		if resp.Status == 200 {
			issue, err = req.prepareIssue(ctx, f.Scopes, resp.Body)
		}
		if err == nil {
			issue.ImportCurrent = current
			issue.ETag = req.markers.clean(resp.Headers.Get("ETag"))
			issue.Modified = req.markers.clean(resp.Headers.Get("Last-Modified"))
			if resp.Status == 304 {
				issue.ETag = cmp.Or(issue.ETag, req.Headers.Get("If-None-Match"))
				issue.Modified = cmp.Or(issue.Modified, req.Headers.Get("If-Modified-Since"))
			}
			result.stage = "accept"
			var next int64
			result.summary, next, err = s.AcceptFeed(ctx, f, clock, issue)
			if err == nil {
				released = true
				result.outcome, result.next = feedAccepted, next
				if result.summary.NotModified {
					result.outcome = feedNotModified
				}
				result.report = fmt.Sprintf("%s; срок: %s", result.summary, deadline(next))
				return result, nil
			}
		}
		switch {
		case errors.Is(err, store.ErrConflict):
			result.reason = "conflict"
			reason = "конфликт идентичности: проверьте издателя"
			blocked = true
		case err == errXML || err == errBase:
			result.reason = "invalid"
			reason = err.Error()
		default:
			if ctx.Err() == nil && !errors.Is(err, store.ErrLease) {
				// The issue transaction rolled back. Record only the failure, then stop this run.
				due, failure := s.FailFeed(ctx, f, clock, "ошибка записи выпуска", false, 0, 0)
				if failure != nil {
					result.stage = "fail"
					return result, errors.Join(err, failure)
				}
				released, result.next = true, due
			}
			return result, err
		}
	default:
		result.reason = "http_status"
		reason = fmt.Sprintf("HTTP %d", resp.Status)
		blocked = slices.Contains([]int{401, 403, 404, 410, 451}, resp.Status)
	}
	attempts := 0
	if resp.Temporary && f.Attempts+1 < c.Policy.MaxAttempts {
		attempts = f.Attempts + 1
	}
	fail := func(write context.Context) error {
		due, failure := s.FailFeed(write, f, clock, reason, blocked, resp.RetryAt, attempts)
		if failure != nil {
			result.stage = "fail"
			return failure
		}
		released = true
		if blocked {
			result.outcome = feedBlocked
		} else {
			result.outcome, result.next = feedRetryWait, due
		}
		return nil
	}
	if resp.Temporary {
		err = httpclient.SaveRetry(ctx, fail)
	} else {
		err = fail(ctx)
	}
	if err != nil {
		return result, err
	}
	if blocked {
		result.report = reason + "; заблокировано до ручной проверки"
	} else {
		result.report = fmt.Sprintf("%s; срок: %s", reason, deadline(result.next))
	}
	return result, ErrPollFailed
}
