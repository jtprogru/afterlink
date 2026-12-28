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

// NormalizeURL проверяет адрес подписки без сети, сохраняя исходные параметры.
func NormalizeURL(raw string) (*url.URL, error) {
	return normalizeURL(raw, httpclient.ValidateFeedURL)
}

func normalizeURL(raw string, validate func(string) (*url.URL, error)) (*url.URL, error) {
	u, err := validate(raw)
	if err == nil && u.Path == "" {
		u.Path = "/"
		return validate(u.String())
	}
	return u, err
}

func normalizeFeed(raw string, interval int) (string, error) {
	u, err := normalizeURL(raw, httpclient.ValidateURL)
	if err != nil || interval < 5 || interval > 1440 {
		return "", store.ErrInvalid
	}
	return u.String(), nil
}

// SourceStore управляет правилами разделов независимо от опроса ленты.
type SourceStore interface {
	RegisterSource(context.Context, store.SourceInput) (int64, error)
	UpdateSource(context.Context, int64, int64, store.SourceInput, int64) error
	AttachFeed(context.Context, int64, int64, string, int) error
	SourceRules(context.Context) ([]store.SourceRule, error)
	FeedRateLimits(context.Context, int64) (map[string]int64, error)
}

func CreateSource(ctx context.Context, s SourceStore, in store.SourceInput, now int64) (int64, error) {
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

func EditSource(ctx context.Context, s SourceStore, id, revision int64, in store.SourceInput, now int64) error {
	if err := normalizeRule(&in); err != nil {
		return err
	}
	return s.UpdateSource(ctx, id, revision, in, now)
}

func AttachFeed(ctx context.Context, s SourceStore, id, revision int64, raw string, interval int) error {
	normalized, err := normalizeFeed(raw, interval)
	if err != nil {
		return err
	}
	return s.AttachFeed(ctx, id, revision, normalized, interval)
}

// Group возвращает группу общего ограничения HTTP для проверенного хоста.
func Group(host string) string {
	for _, domain := range source.Domains() {
		if host == domain || strings.HasSuffix(host, "."+domain) {
			return domain
		}
	}
	return host
}

func resolveLink(base *url.URL, raw string) (*url.URL, error) {
	raw, _, _ = strings.Cut(raw, "#")
	// От ленты можно наследовать хост, но не путь и не параметры.
	if strings.HasPrefix(raw, "/") && !strings.HasPrefix(raw, "//") {
		raw = "https://" + base.Host + raw
	}
	u, err := httpclient.ValidateURL(raw)
	if err != nil || u.String() == base.String() {
		return nil, store.ErrInvalid
	}
	return u, nil
}

func matches(scope store.FeedScope, u *url.URL) bool {
	prefix := strings.TrimSuffix(scope.PathPrefix, "/")
	return scope.Host == u.Host && (u.Path == prefix || strings.HasPrefix(u.Path, prefix+"/"))
}

// SourceRules вычисляет общие паузы и оставляет для показа только хост ленты.
func SourceRules(ctx context.Context, s SourceStore, now int64) ([]store.SourceRule, error) {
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
		for i := range rule.Subscriptions {
			sub := &rule.Subscriptions[i]
			u, err := httpclient.ValidateURL(sub.URL)
			if err != nil {
				sub.URL = "Недопустимый адрес ленты"
				continue
			}
			sub.URL = u.Host
			if sub.State == "active" || sub.State == "priming" {
				pauses[sub.FeedID] = max(pauses[sub.FeedID], limits[Group(rule.Host)], limits[Group(u.Host)])
			}
		}
	}
	for _, rule := range rules {
		for i := range rule.Subscriptions {
			sub := &rule.Subscriptions[i]
			sub.RateLimitedUntil = pauses[sub.FeedID]
		}
	}
	return rules, nil
}
