package worker

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"time"

	"github.com/jtprogru/afterlink/internal/httpclient"
	"github.com/jtprogru/afterlink/internal/source"
)

func siteError(err error) bool {
	return errors.Is(err, httpclient.ErrResponse) || errors.Is(err, httpclient.ErrTransport) || errors.Is(err, httpclient.ErrUnsafe)
}

// Only a redirect or an image may wait once for a short reservation. The
// second Get still has to win the reservation and recheck the lease.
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
	if err != nil || !next.SameArticle(base) {
		return source.Address{}, httpclient.ErrUnsafe
	}
	_, err = httpclient.ValidateURL(next.URL)
	return next, err
}

func unavailableStatus(status int) bool {
	switch status {
	case 401, 403, 404, 410, 451:
		return true
	}
	return false
}
