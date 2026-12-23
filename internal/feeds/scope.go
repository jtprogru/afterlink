package feeds

import (
	"context"
	"net/url"
	"strings"
	"unicode"

	"github.com/jtprogru/afterlink/internal/httpclient"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

func normalizeRule(in *store.SourceInput) error {
	in.Name = strings.TrimSpace(in.Name)
	in.Question = strings.TrimSpace(in.Question)
	if in.Name == "" || len(in.Name) > 512 || len(in.Question) > 4096 || strings.IndexFunc(in.Name+in.Question, unicode.IsControl) >= 0 {
		return store.ErrInvalid
	}
	home, err := httpclient.ValidateURL(in.HomeURL)
	if err != nil {
		return store.ErrInvalid
	}
	in.HomeURL = home.String()
	if strings.ContainsAny(in.Host, "/?#") || !strings.HasPrefix(in.PathPrefix, "/") || strings.ContainsAny(in.PathPrefix, "?#") || strings.Contains(in.PathPrefix, "//") {
		return store.ErrInvalid
	}
	scope, err := httpclient.ValidateURL("https://" + in.Host + in.PathPrefix)
	if err != nil || strings.Contains(scope.Path, "*") {
		return store.ErrInvalid
	}
	in.Host = scope.Host
	in.PathPrefix = scope.Path
	return nil
}

func normalizeFeed(raw string, interval int) (string, error) {
	u, err := httpclient.ValidateURL(raw)
	if err != nil || interval < 5 || interval > 1440 {
		return "", store.ErrInvalid
	}
	if u.Path == "" {
		u.Path = "/"
		if _, err := httpclient.ValidateURL(u.String()); err != nil {
			return "", store.ErrInvalid
		}
	}
	return u.String(), nil
}

func CreateSource(ctx context.Context, s *store.Store, in store.SourceInput, now int64) (int64, error) {
	if err := normalizeRule(&in); err != nil {
		return 0, err
	}
	if in.IntervalMinutes == 0 {
		in.IntervalMinutes = 30
	}
	if in.FeedURL != "" {
		raw, err := normalizeFeed(in.FeedURL, in.IntervalMinutes)
		if err != nil {
			return 0, err
		}
		in.FeedURL = raw
	}
	return s.RegisterSource(ctx, in)
}

func EditSource(ctx context.Context, s *store.Store, id, revision int64, in store.SourceInput, now int64) error {
	if err := normalizeRule(&in); err != nil {
		return err
	}
	return s.UpdateSource(ctx, id, revision, in, now)
}

func AttachFeed(ctx context.Context, s *store.Store, id, revision int64, raw string, interval int) error {
	normalized, err := normalizeFeed(raw, interval)
	if err != nil {
		return err
	}
	return s.AttachFeed(ctx, id, revision, normalized, interval)
}

func group(host string) string {
	for _, domain := range source.Domains() {
		if host == domain || strings.HasSuffix(host, "."+domain) {
			return domain
		}
	}
	return host
}

func resolveLink(base *url.URL, raw string) (*url.URL, error) {
	ref, err := url.Parse(raw)
	if err != nil || ref.Opaque != "" || ref.Host == "" && ref.Path == "" && ref.RawQuery == "" {
		return nil, store.ErrInvalid
	}
	raw, _, _ = strings.Cut(raw, "#")
	if ref.IsAbs() {
		return httpclient.ValidateURL(raw)
	}
	if strings.HasPrefix(raw, "//") {
		return httpclient.ValidateURL("https:" + raw)
	}
	// Validate the original spelling before ResolveReference collapses dot segments and escaped slashes.
	if _, err := httpclient.ValidateURL("https://" + base.Host + "/" + strings.TrimPrefix(raw, "/")); err != nil {
		return nil, err
	}
	ref.Fragment, ref.RawFragment = "", ""
	return httpclient.ValidateURL(base.ResolveReference(ref).String())
}

func matches(scope store.FeedScope, u *url.URL) bool {
	prefix := strings.TrimSuffix(scope.PathPrefix, "/")
	return scope.Host == u.Host && (u.Path == prefix || strings.HasPrefix(u.Path, prefix+"/"))
}

// SourceRules applies shared HTTP pauses before filtering the list or removing feed queries for display.
func SourceRules(ctx context.Context, s *store.Store, now int64) ([]store.SourceRule, error) {
	rules, err := s.SourceRules(ctx)
	if err != nil {
		return nil, err
	}
	limits, err := s.FeedRateLimits(ctx, now)
	if err != nil {
		return nil, err
	}
	pauses := make(map[int64]int64)
	for _, rule := range rules {
		for _, sub := range rule.Subscriptions {
			if sub.State != "active" && sub.State != "priming" {
				continue
			}
			u, err := httpclient.ValidateURL(sub.URL)
			if err != nil {
				return nil, store.ErrConflict
			}
			pauses[sub.FeedID] = max(pauses[sub.FeedID], limits[group(rule.Host)], limits[group(u.Host)])
		}
	}
	for _, rule := range rules {
		for i := range rule.Subscriptions {
			sub := &rule.Subscriptions[i]
			sub.RateLimitedUntil = pauses[sub.FeedID]
			sub.URL, _, _ = strings.Cut(sub.URL, "?")
		}
	}
	return rules, nil
}
