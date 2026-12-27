package web

import (
	"cmp"
	"net/http"
	"strings"

	"github.com/jtprogru/afterlink/internal/httpclient"
	"github.com/jtprogru/afterlink/internal/store"
)

type uiFeedOption struct{ ID, Name string }

type uiFeedOrigin struct {
	uiFeedOption
	FirstSeen, LastSeen *int64
}

type uiFinding struct {
	ID, Title, Author, Site, Original, ArticleID string
	Published                                    *string
	FirstSeen, LastSeen                          *int64
	Decision, Reaction                           string
	Local, Supported, OriginRemoved              bool
	Feeds                                        []uiFeedOrigin
}

func uiInbox(r *http.Request, p inboxPage) (any, error) {
	start, end, options, err := uiBounds(r, "subscriptions", len(p.Subscriptions))
	if err != nil {
		return nil, err
	}
	subscriptions := make([]uiFeedOption, 0, end-start)
	for _, sub := range p.Subscriptions[start:end] {
		subscriptions = append(subscriptions, uiFeedOption{uiID(sub.ID), sub.Name})
	}
	f := p.Filter
	selected := ""
	if f.SubscriptionID != 0 {
		selected = uiID(f.SubscriptionID)
	}
	items := make([]uiFinding, 0, len(p.Items))
	for _, d := range p.Items {
		item := uiFinding{
			ID: uiID(d.ID), Title: cmp.Or(strings.TrimSpace(d.Title), "Публикация №"+uiID(d.ID)), Author: d.Author,
			ArticleID: string(d.ArticleID), Decision: d.Decision, Reaction: cmp.Or(d.Reaction, "none"), Local: d.Local,
			FirstSeen: uiTime(d.FirstSeen), LastSeen: uiTime(d.LastSeen), OriginRemoved: d.OriginRemoved, Feeds: make([]uiFeedOrigin, 0, len(d.Feeds)),
		}
		if u, err := httpclient.ValidateURL(d.URL); err == nil {
			item.Site, item.Original, item.Supported = u.Host, u.String(), d.Supported
		}
		if d.PublishedAt != "" {
			item.Published = &d.PublishedAt
		}
		for _, origin := range d.Feeds {
			item.Feeds = append(item.Feeds, uiFeedOrigin{uiFeedOption{uiID(origin.ID), origin.Name}, uiTime(origin.FirstSeen), uiTime(origin.LastSeen)})
		}
		items = append(items, item)
	}
	return map[string]any{
		"Query": f.Query, "State": f.State, "Sort": f.Sort, "Reaction": f.Reaction, "Reactions": p.Reactions,
		"SubscriptionID": selected, "Subscriptions": subscriptions, "Options": options,
		"Items": items, "Paging": uiPage{Page: p.Page, Size: f.PageSize(), HasNext: p.More},
	}, nil
}

type uiFeedStatus struct {
	ID, Revision, Host, Format, State                             string
	IntervalMinutes, ErrorCount                                   int
	Error, Summary                                                string
	Blocked                                                       bool
	LastAttempt, LastSuccess, Next, Retry, LimitedUntil, Baseline *int64
}

type uiDirectFeed struct {
	uiFeedStatus
	Name                  string
	URLMask               bool
	Attempts              int
	EnabledAt, LeaseUntil *int64
}

type uiSectionFeed struct {
	uiFeedStatus
	FeedID, Shared string
}

type uiSourceRule struct {
	ID, Revision, Name, Host, PathPrefix, HomeURL, Question string
	Subscriptions                                           []uiSectionFeed
	Paging                                                  uiPage
}

func uiSources(r *http.Request, p sourcesPage) (any, error) {
	start, end, paging, err := uiBounds(r, "page", len(p.Rules))
	if err != nil {
		return nil, err
	}
	rules := make([]uiSourceRule, 0, end-start)
	for _, rule := range p.Rules[start:end] {
		id := uiID(rule.ID)
		a, b, bindings, err := uiBounds(r, "bindings_"+id, len(rule.Subscriptions))
		if err != nil {
			return nil, err
		}
		row := uiSourceRule{
			ID: id, Revision: uiID(rule.Revision), Name: rule.Name, Host: rule.Host,
			PathPrefix: rule.PathPrefix, Question: rule.Question, Paging: bindings, Subscriptions: make([]uiSectionFeed, 0, b-a),
		}
		if u, e := httpclient.ValidateURL(rule.HomeURL); e == nil {
			row.HomeURL = u.String()
		}
		for _, sub := range rule.Subscriptions[a:b] {
			// SourceRules уже заменил URL на хост. Не выдаём исходный адрес даже при ошибке проекции.
			host := sub.URL
			if strings.ContainsAny(host, "/:?@#") {
				host = ""
			}
			status := uiFeedStatus{
				ID: uiID(sub.ID), Revision: uiID(sub.Revision), Host: host, Format: sub.Format, State: sub.State,
				IntervalMinutes: sub.IntervalMinutes, ErrorCount: int(sub.ErrorCount), Error: cmp.Or(sub.Error, sub.Blocked),
				Summary: sub.Summary, Blocked: sub.Blocked != "", LastAttempt: uiTime(sub.LastAttempt), LastSuccess: uiTime(sub.LastSuccess),
				Next: uiTime(sub.Next), Retry: uiTime(sub.Retry), LimitedUntil: uiTime(sub.RateLimitedUntil), Baseline: uiTime(sub.Baseline),
			}
			row.Subscriptions = append(row.Subscriptions, uiSectionFeed{status, uiID(sub.FeedID), sub.Shared})
		}
		rules = append(rules, row)
	}
	return map[string]any{"Query": p.Query, "State": p.State, "Archived": p.Archived, "Paging": paging, "Rules": rules}, nil
}

func uiDirectFeeds(r *http.Request, p directFeedsPage) (any, error) {
	start, end, paging, err := uiBounds(r, "page", len(p.Feeds))
	if err != nil {
		return nil, err
	}
	rows := make([]uiDirectFeed, 0, end-start)
	future := func(t int64) *int64 {
		if t <= p.Now {
			return nil
		}
		return &t
	}
	for _, f := range p.Feeds[start:end] {
		status := uiFeedStatus{
			ID: uiID(f.ID), Revision: uiID(f.Revision), Host: f.Host, Format: f.Format, State: f.State,
			IntervalMinutes: f.IntervalMinutes, ErrorCount: f.ErrorCount, Error: cmp.Or(f.Error, f.BlockedReason),
			Summary: f.Summary, Blocked: f.BlockedReason != "", LastAttempt: uiTime(f.LastAttemptAt), LastSuccess: uiTime(f.LastSuccessAt),
			Next: uiTime(f.NextPollAt), Retry: future(f.RetryAt), LimitedUntil: future(f.LimitedUntil), Baseline: uiTime(f.BaselineAt),
		}
		rows = append(rows, uiDirectFeed{status, f.Name, f.URLMask, f.Attempts, uiTime(f.EnabledAt), future(f.LeaseUntil)})
	}
	// Только публичные ссылки из DiscoverLinks. Никогда не сериализуем форму POST.
	return map[string]any{"Query": p.Query, "State": p.State, "Archived": p.Archived, "Paging": paging, "Feeds": rows, "Candidates": append([]string{}, p.Candidates...)}, nil
}

func (s *Server) uiFeeds(r *http.Request, name string, data any) (any, error) {
	switch name {
	case "inbox":
		return uiInbox(r, data.(inboxPage))
	case "sources":
		return uiSources(r, data.(sourcesPage))
	case "direct_feeds":
		return uiDirectFeeds(r, data.(directFeedsPage))
	case "feed_delete":
		p := data.(feedDeletePage)
		return map[string]any{
			"ID": uiID(p.ID), "Name": p.Name, "Host": p.Host, "Token": p.Token,
			"Observations": p.Observations, "Total": p.Total, "Removed": p.Removed, "Shared": p.Shared,
			"KeptArticle": p.KeptArticle, "KeptSkipped": p.KeptSkipped, "KeptReaction": p.KeptReaction,
		}, nil
	default:
		return nil, store.ErrInvalid
	}
}
