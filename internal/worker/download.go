package worker

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/jtprogru/afterlink/internal/httpclient"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

func siteError(err error) bool {
	return errors.Is(err, httpclient.ErrResponse) || errors.Is(err, httpclient.ErrTransport) || errors.Is(err, httpclient.ErrUnsafe)
}

// Only a redirect or an image may wait once for a short reservation. The
// second Get still has to win the reservation and recheck the lease.
func (t *task) get(ctx context.Context, kind, raw string) (httpclient.Response, error) {
	first := kind == "html" && t.j.RedirectHops == 0
	attempt := t.j.Attempts
	if first {
		attempt++
	} else if kind == "img" {
		attempt = 1
	}
	req := httpclient.Request{Kind: kind, URL: raw, Address: t.j.Address, Attempt: attempt,
		Authorize: func(ctx context.Context, tx *sql.Tx, ms int64) error {
			return store.AuthorizeJob(ctx, tx, t.j, first, ms)
		}}
	r, err := getWithSpacing(ctx, t.client, req, first, t.now)
	if first && r.Sent {
		t.j.Attempts = attempt
		t.j.Stage = "download"
	}
	return r, err
}

func getWithSpacing(ctx context.Context, client *httpclient.Client, req httpclient.Request, first bool, now func() time.Time) (httpclient.Response, error) {
	r, err := client.Get(ctx, req)
	if err != nil || first || r.Until == 0 {
		return r, err
	}
	delay := time.UnixMilli(r.Until).Sub(now())
	if delay > client.Policy.MaxDelay {
		return r, nil
	}
	if err = wait(ctx, delay); err != nil {
		return httpclient.Response{}, err
	}
	return client.Get(ctx, req)
}

func redirect(base source.Address, location string) (source.Address, error) {
	ref, err := url.Parse(location)
	if err != nil || ref.Path == "" {
		return source.Address{}, httpclient.ErrUnsafe
	}
	// ResolveReference would erase dot segments before the adapter could reject them.
	for segment := range strings.SplitSeq(ref.Path, "/") {
		if segment == "." || segment == ".." {
			return source.Address{}, httpclient.ErrUnsafe
		}
	}
	u, err := url.Parse(base.URL)
	if err != nil {
		return source.Address{}, httpclient.ErrUnsafe
	}
	next, err := source.Resolve(u.ResolveReference(ref).String())
	if err != nil || next.Adapter != base.Adapter || next.ExternalKey != base.ExternalKey {
		return source.Address{}, httpclient.ErrUnsafe
	}
	_, err = httpclient.ValidateURL(next.URL)
	return next, err
}

func (t *task) download(ctx context.Context) ([]byte, string, error) {
	j := &t.j
	addr := j.Address
	if j.RedirectHops != 0 {
		next, err := redirect(addr, j.RedirectURL)
		if err != nil || next.URL != j.RedirectURL || j.RedirectHops < 1 || j.RedirectHops > 3 || j.Attempts < 1 {
			msg, err := t.fail(ctx, "Недопустимый сохранённый переход")
			return nil, msg, err
		}
		addr = next
	}
	if j.Attempts > t.client.Policy.MaxAttempts || j.Attempts == t.client.Policy.MaxAttempts && j.RedirectHops == 0 {
		msg, err := t.fail(ctx, "Исчерпаны попытки загрузки")
		return nil, msg, err
	}
	for {
		r, err := t.get(ctx, "html", addr.URL)
		var reason string
		var unavailable bool
		switch {
		case r.Temporary && r.Status != 0 && j.Attempts < t.client.Policy.MaxAttempts:
			reason = fmt.Sprintf("HTTP %d", r.Status)
		case err != nil:
			if !siteError(err) {
				return nil, "", err
			}
			if !r.Sent {
				msg, err := t.fail(ctx, err.Error())
				return nil, msg, err
			}
			reason = err.Error()
		case r.Until > 0:
			err = t.s.Wait(ctx, *j, r.Until, j.RedirectURL, j.RedirectHops, t.now)
			return nil, "Пауза HTTP для " + j.Address.Adapter + " до " + deadline(r.Until), err
		case r.Status == 200:
			return r.Body, "", nil
		case r.Status == 301 || r.Status == 302 || r.Status == 303 || r.Status == 307 || r.Status == 308:
			next, err := redirect(addr, r.Headers.Get("Location"))
			if err == nil && j.RedirectHops < 3 {
				addr = next
				j.RedirectHops++
				j.RedirectURL = addr.URL
				continue
			}
			reason = "Недопустимый переход HTTP"
		default:
			reason = fmt.Sprintf("HTTP %d", r.Status)
			unavailable = unavailableStatus(r.Status)
		}
		msg, err := t.reject(ctx, reason, unavailable, r.Temporary, r.RetryAt)
		return nil, msg, err
	}
}

func unavailableStatus(status int) bool {
	switch status {
	case 401, 403, 404, 410, 451:
		return true
	}
	return false
}

func (t *task) reject(ctx context.Context, reason string, unavailable, temporary bool, retryAt int64) (string, error) {
	if temporary && t.j.Attempts < t.client.Policy.MaxAttempts {
		return reason + ", повтор в " + deadline(retryAt), httpclient.SaveRetry(ctx, func(write context.Context) error {
			return t.s.Retry(write, t.j, reason, retryAt, t.now)
		})
	}
	return "Ошибка: " + reason, t.s.FailDownload(ctx, t.j, reason, unavailable, temporary, t.now)
}
