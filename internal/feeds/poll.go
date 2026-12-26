package feeds

import (
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/jtprogru/afterlink/internal/httpclient"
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
	AcceptFeed(context.Context, store.FeedLease, func() time.Time, store.FeedIssue) (string, int64, error)
}

type pollRequest struct {
	httpclient.Request
	base    *url.URL
	markers feedMarkers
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
		if r.Gate == nil {
			for _, sub := range scopes {
				if matches(sub, u) {
					candidate.Matches = append(candidate.Matches, sub)
				}
			}
			if len(candidate.Matches) == 0 {
				issue.Outside++
				continue
			}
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
	var failed int
	for _, id := range ids {
		report, err := PollOne(ctx, s, c, id, 0)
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

func newPollRequest(s FeedStore, f store.FeedLease) (pollRequest, error) {
	r := pollRequest{Request: httpclient.Request{Kind: "feed", URL: f.URL, Attempt: f.Attempts + 1}}
	var err error
	var priming bool
	if provider, ok := s.(feedGateProvider); ok {
		r.base, err = NormalizeURL(f.URL)
		if err != nil || r.base.String() != f.URL || r.base.Host != f.Host || Digest(f.URL) != f.URLDigest {
			return r, httpclient.ErrUnsafe
		}
		r.Gate = provider.FeedGate(f)
		if r.Gate == nil {
			return r, store.ErrInvalid
		}
		r.Groups = []string{Group(r.base.Host)}
		r.markers = markersFor(r.base)
		priming = f.Priming
	} else {
		r.base, err = httpclient.ValidateURL(f.URL)
		if err != nil {
			return r, err
		}
		r.Authorize = f.Authorize
		groups := []string{Group(r.base.Host)}
		for _, sub := range f.Scopes {
			groups = append(groups, Group(sub.Host))
			priming = priming || sub.Priming
		}
		slices.Sort(groups)
		r.Groups = slices.Compact(groups)
	}
	if !priming {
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
	return pollOne(ctx, s, c, id, revision, false)
}

// ImportCurrent запрашивает полный текущий выпуск прямой подписки, даже если его ETag не изменился.
func ImportCurrent(ctx context.Context, s FeedStore, c *httpclient.Client, id, revision int64) (string, error) {
	if _, ok := s.(feedGateProvider); !ok || revision <= 0 {
		return "", store.ErrInvalid
	}
	return pollOne(ctx, s, c, id, revision, true)
}

func pollOne(ctx context.Context, s FeedStore, c *httpclient.Client, id, revision int64, current bool) (report string, err error) {
	clock := feedClock(c)
	f, err := s.ClaimFeed(ctx, id, revision, clock, c.Policy.Timeout+30*time.Second, c.Policy.MaxAttempts)
	if err != nil {
		return "", err
	}
	if f.Token == "" {
		return fmt.Sprintf("отложено до %s", deadline(f.Until)), nil
	}
	// Only a committed success/failure releases the lease itself. Clean up after cancellation or throttling too.
	released := false
	defer func() {
		if !released {
			releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
			defer cancel()
			if e := s.ReleaseFeed(releaseCtx, f); e != nil {
				err = e
			}
		}
	}()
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
	if err == nil && !resp.Sent && resp.Until > 0 && revision > 0 && req.Gate != nil && (f.Priming || current) {
		if wait := time.UnixMilli(resp.Until).Sub(clock()); wait <= 6*time.Second {
			select {
			case <-ctx.Done():
				return "", ctx.Err()
			case <-time.After(wait):
				resp, err = c.Get(ctx, req.Request)
			}
		}
	}
	if ctx.Err() != nil && !resp.Temporary {
		return "", ctx.Err()
	}
	if resp.Until > 0 && resp.Status == 0 && err == nil {
		return fmt.Sprintf("пауза HTTP до %s", deadline(resp.Until)), nil
	}
	var reason string
	var blocked bool
	switch {
	case resp.Temporary && resp.Status != 0:
		reason = fmt.Sprintf("HTTP %d", resp.Status)
	case errors.Is(err, httpclient.ErrUnsafe):
		reason = "небезопасный адрес или соединение"
		blocked = true
	case errors.Is(err, httpclient.ErrTransport):
		reason = "ошибка сети"
	case errors.Is(err, httpclient.ErrResponse):
		reason = "недопустимый ответ"
	case err != nil:
		return "", err
	case resp.Status == 200 || resp.Status == 304:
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
			var next int64
			report, next, err = s.AcceptFeed(ctx, f, clock, issue)
			if err == nil {
				released = true
				return fmt.Sprintf("%s; срок: %s", report, deadline(next)), nil
			}
		}
		switch {
		case errors.Is(err, store.ErrConflict):
			reason = "конфликт идентичности: проверьте издателя"
			blocked = true
		case err == errXML || err == errBase:
			reason = err.Error()
		default:
			if ctx.Err() == nil && !errors.Is(err, store.ErrLease) {
				// The issue transaction rolled back. Record only the failure, then stop this run.
				_, failure := s.FailFeed(ctx, f, clock, "ошибка записи выпуска", false, 0, 0)
				if failure != nil {
					return "", errors.Join(err, failure)
				}
				released = true
			}
			return "", err
		}
	default:
		reason = fmt.Sprintf("HTTP %d", resp.Status)
		blocked = slices.Contains([]int{401, 403, 404, 410, 451}, resp.Status)
	}
	attempts := 0
	if resp.Temporary && f.Attempts+1 < c.Policy.MaxAttempts {
		attempts = f.Attempts + 1
	}
	var due int64
	fail := func(write context.Context) error {
		var failure error
		due, failure = s.FailFeed(write, f, clock, reason, blocked, resp.RetryAt, attempts)
		released = failure == nil
		return failure
	}
	if resp.Temporary {
		err = httpclient.SaveRetry(ctx, fail)
	} else {
		err = fail(ctx)
	}
	if err != nil {
		return "", err
	}
	if blocked {
		return reason + "; заблокировано до ручной проверки", ErrPollFailed
	}
	return fmt.Sprintf("%s; срок: %s", reason, deadline(due)), ErrPollFailed
}
