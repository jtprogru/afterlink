//go:build e2e

package e2e

import (
	"context"
	"strings"

	"github.com/jtprogru/afterlink/internal/feeds"
	"github.com/jtprogru/afterlink/internal/store"
	"github.com/jtprogru/afterlink/internal/web"
)

type subscriptionScenario struct {
	web.AppStore
	feeds.SourceStore
}

func (*subscriptionScenario) Health(context.Context) error { return nil }

func (*subscriptionScenario) Feeds(context.Context) ([]store.DirectFeed, error) {
	return []store.DirectFeed{{ID: 7, SubscriptionID: 27, Revision: 9, Name: strings.Repeat("Новости", 30), Host: "rss.example", State: "active", IntervalMinutes: 30}}, nil
}

func (*subscriptionScenario) SourceRules(context.Context) ([]store.SourceRule, error) {
	return []store.SourceRule{{ID: 1, Revision: 2, SourceInput: store.SourceInput{Name: strings.Repeat("Команда", 30), Host: "example.org", HomeURL: "https://example.org/team/", PathPrefix: "/team/"}, Subscriptions: []store.Subscription{
		{ID: 31, FeedID: 7, Revision: 9, State: "active", URL: "https://rss.example/private-marker", IntervalMinutes: 30},
		{ID: 32, FeedID: 8, Revision: 4, State: "retired", URL: "https://old.example/", IntervalMinutes: 30},
	}}}, nil
}

func (*subscriptionScenario) FeedRateLimits(context.Context, int64) (map[string]int64, error) {
	return nil, nil
}

func (*subscriptionScenario) ChangeSubscription(context.Context, int64, int64, string, int64) error {
	return store.ErrInvalid
}
func (*subscriptionScenario) SetFeedInterval(context.Context, int64, int64, int) error {
	return store.ErrInvalid
}
func (*subscriptionScenario) UnblockFeed(context.Context, int64, int64) error {
	return store.ErrInvalid
}
