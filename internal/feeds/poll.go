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

func prepareIssue(ctx context.Context, base *url.URL, scopes []store.FeedScope, body []byte) (store.FeedIssue, error) {
	decoded, err := Decode(body)
	if err != nil {
		return store.FeedIssue{}, err
	}
	issue := store.FeedIssue{Format: decoded.Format, Read: len(decoded.Items) + decoded.Invalid, Invalid: decoded.Invalid}
	for _, item := range decoded.Items {
		if err := ctx.Err(); err != nil {
			return issue, err
		}
		u, err := resolveLink(base, item.Link)
		if err != nil {
			issue.Invalid++
			continue
		}
		candidate := store.FeedCandidate{URL: u.String(), Meta: source.Metadata{Title: item.Title, Author: item.Author, PublishedAt: item.PublishedAt}}
		for _, sub := range scopes {
			if matches(sub, u) {
				candidate.Matches = append(candidate.Matches, sub)
			}
		}
		if len(candidate.Matches) == 0 {
			issue.Outside++
			continue
		}
		addr, err := source.Resolve(candidate.URL)
		if err == nil {
			candidate.Identity = store.ArticleIdentity(addr)
			candidate.Address = addr
		} else if slices.Contains(source.Domains(), group(u.Host)) {
			issue.Invalid++
			continue
		} else {
			candidate.Identity = "url:" + candidate.URL
		}
		candidate.Digest = fmt.Sprintf("%x", sha256.Sum256([]byte(candidate.Identity)))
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

func PollDue(ctx context.Context, s *store.Store, c *httpclient.Client, out io.Writer) error {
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

func PollOne(ctx context.Context, s *store.Store, c *httpclient.Client, id, revision int64) (report string, err error) {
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
			if e := s.ReleaseFeed(context.WithoutCancel(ctx), f); e != nil {
				err = e
			}
		}
	}()
	base, parseErr := httpclient.ValidateURL(f.URL)
	var resp httpclient.Response
	if parseErr == nil {
		groups := []string{group(base.Host)}
		priming := false
		for _, sub := range f.Scopes {
			groups = append(groups, group(sub.Host))
			priming = priming || sub.Priming
		}
		slices.Sort(groups)
		headers := make(http.Header)
		if !priming {
			headers.Set("If-None-Match", f.ETag)
			headers.Set("If-Modified-Since", f.Modified)
		}
		resp, err = c.Get(ctx, httpclient.Request{Kind: "feed", URL: f.URL, Attempt: f.Attempts + 1, Groups: slices.Compact(groups), Headers: headers, Authorize: f.Authorize})
	} else {
		err = parseErr
	}
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if resp.Until > 0 && resp.Status == 0 && err == nil {
		return fmt.Sprintf("пауза HTTP до %s", deadline(resp.Until)), nil
	}
	var reason string
	var blocked bool
	switch {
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
			issue, err = prepareIssue(ctx, base, f.Scopes, resp.Body)
		}
		if err == nil {
			issue.ETag = resp.Headers.Get("ETag")
			issue.Modified = resp.Headers.Get("Last-Modified")
			if resp.Status == 304 {
				issue.ETag = cmp.Or(issue.ETag, f.ETag)
				issue.Modified = cmp.Or(issue.Modified, f.Modified)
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
		case errors.Is(err, errXML):
			reason = errXML.Error()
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
	due, err := s.FailFeed(ctx, f, clock, reason, blocked, resp.RetryAt, attempts)
	if err != nil {
		return "", err
	}
	released = true
	if blocked {
		return reason + "; заблокировано до ручной проверки", ErrPollFailed
	}
	return fmt.Sprintf("%s; срок: %s", reason, deadline(due)), ErrPollFailed
}
