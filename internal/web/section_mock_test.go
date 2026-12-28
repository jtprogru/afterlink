package web

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jtprogru/afterlink/internal/httpclient"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

type subscriptionChange struct {
	revision int64
	action   string
	err      error
}

type sectionMock struct {
	catalogReader
	sectionSpy
	intakeSpy
	processingStore
	cardActions
	httpclient.Gate
	now      time.Time
	rule     store.SourceRule
	limits   map[string]int64
	changes  []subscriptionChange
	page     store.InboxPage
	filter   store.InboxFilter
	lease    store.FeedLease
	issues   []store.FeedIssue
	attached int
}

func sectionServer(t *testing.T) (*Server, *sectionMock) {
	t.Helper()
	m := &sectionMock{intakeSpy: intakeSpy{t: t}, now: time.Unix(120, 0), page: store.InboxPage{Page: 1}}
	s, err := newServer(m, coreHost)
	if err != nil {
		t.Fatal(err)
	}
	s.intake, s.sections, s.processing, s.actions = m, m, m, m
	s.now = func() time.Time { return m.now }
	s.client = &httpclient.Client{Policy: httpclient.DefaultPolicy(), Transport: &sourceTransport{}, Now: s.now}
	if _, err := s.routes(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if len(m.changes) != 0 || len(m.decisions) != 0 || m.want != nil {
			t.Error("пропущена запись", m.changes, m.decisions, m.want)
		}
	})
	return s, m
}

func (m *sectionMock) SourceRules(context.Context) ([]store.SourceRule, error) {
	rule := m.rule
	rule.Subscriptions = slices.Clone(rule.Subscriptions)
	return []store.SourceRule{rule}, nil
}

func (m *sectionMock) FeedRateLimits(_ context.Context, now int64) (map[string]int64, error) {
	if now != m.now.UnixMilli() {
		m.t.Fatal("неверное время проверки паузы", now)
	}
	return m.limits, nil
}

func (m *sectionMock) AttachFeed(_ context.Context, id, revision int64, raw string, interval int) error {
	m.attached++
	if id != 1 || interval != 30 {
		m.t.Fatal("неверный источник или интервал", id, interval)
	}
	if m.attached == 11 && revision == 1 && raw == "https://rss.example/rss" {
		return store.ErrConflict
	}
	if revision != int64(m.attached) || raw != fmt.Sprintf("https://rss.example/private-marker/%d", m.attached) {
		m.t.Fatal("неожиданное подключение ленты", revision, raw)
	}
	return nil
}

func (m *sectionMock) SetFeedInterval(_ context.Context, id, revision int64, minutes int) error {
	if id != 1 || revision != 3 || m.interval != 0 {
		m.t.Fatal("неожиданное изменение интервала", id, revision)
	}
	m.interval = minutes
	return nil
}

func (m *sectionMock) ChangeSubscription(_ context.Context, id, revision int64, action string, now int64) error {
	if len(m.changes) == 0 || id != 1 || revision != m.changes[0].revision || action != m.changes[0].action || now != m.now.UnixMilli() {
		m.t.Fatal("неожиданное изменение подписки", id, revision, action, now)
	}
	err := m.changes[0].err
	m.changes = m.changes[1:]
	return err
}

func (m *sectionMock) Inbox(_ context.Context, f store.InboxFilter) (store.InboxPage, error) {
	m.filter = f
	return m.page, nil
}

func (m *sectionMock) DecideDiscovery(ctx context.Context, id int64, expected, action string, now int64) error {
	if now != m.now.UnixMilli() {
		m.t.Fatal("неверное время решения", now)
	}
	return m.intakeSpy.DecideDiscovery(ctx, id, expected, action, now)
}

func (m *sectionMock) QueueArticle(context.Context, source.ArticleID, string, int64, int64, ...int64) (int64, error) {
	m.t.Fatal("добавление ссылки не должно запускать загрузку")
	return 0, store.ErrInvalid
}

func (m *sectionMock) ClaimFeed(_ context.Context, id, revision int64, clock func() time.Time, _ time.Duration, _ int) (store.FeedLease, error) {
	if id != m.lease.ID || revision != m.lease.Revision || clock() != m.now {
		m.t.Fatal("неожиданный опрос ленты", id, revision)
	}
	return m.lease, nil
}

func (m *sectionMock) FeedGate(store.FeedLease) httpclient.Gate { return m }

func (m *sectionMock) Reserve(_ context.Context, groups []string, now func() int64, _ int64) (int64, error) {
	if !slices.Equal(groups, []string{"feed.example", "habr.com"}) || now() != m.now.UnixMilli() {
		m.t.Fatal("неверные группы или время допуска", groups)
	}
	return 0, nil
}

func (m *sectionMock) AcceptFeed(_ context.Context, lease store.FeedLease, _ func() time.Time, issue store.FeedIssue) (store.FeedSummary, int64, error) {
	if lease.Token != m.lease.Token || lease.Revision != m.lease.Revision {
		m.t.Fatal("неверная аренда", lease)
	}
	m.issues = append(m.issues, issue)
	return issue.Summary(), m.now.Add(time.Minute).UnixMilli(), nil
}
