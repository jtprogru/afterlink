//go:build e2e

package e2e

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

type discoveryFixture struct {
	rule      store.SourceRule
	stale     bool
	action31  string
	skipped32 bool
}

func (*browserLibrary) Feeds(context.Context) ([]store.DirectFeed, error) { return nil, nil }

// В демо форма доступна, но подключать произвольную ленту нельзя.
func (*browserLibrary) CreateFeed(context.Context, string, string, int, *int64) (int64, bool, error) {
	return 0, false, store.ErrInvalid
}

func (m *browserLibrary) SourceRules(context.Context) ([]store.SourceRule, error) {
	var rules []store.SourceRule
	if rule := m.discovery.rule; rule.ID != 0 {
		// Обработчики заменяют адреса хостами и удаляют из среза подписки другой вкладки.
		rule.Subscriptions = slices.Clone(rule.Subscriptions)
		rules = append(rules, rule)
	}
	if m.kind == "corpus" {
		rules = append(rules, store.SourceRule{ID: 1, Revision: 1,
			SourceInput:   store.SourceInput{Name: "Инфраструктура", HomeURL: "https://habr.com/ru/", Host: "habr.com", PathPrefix: "/ru/"},
			Subscriptions: []store.Subscription{{ID: 1, FeedID: 1, Revision: 2, State: "active", URL: feedURL, Format: "RSS", IntervalMinutes: 5}},
		})
	}
	return rules, nil
}

func (m *browserLibrary) FeedRateLimits(_ context.Context, now int64) (map[string]int64, error) {
	if now != m.now.UnixMilli() {
		m.t.Errorf("FeedRateLimits: неожиданное время %d", now)
		return nil, store.ErrInvalid
	}
	if m.kind == "corpus" {
		return map[string]int64{"habr.com": m.now.Add(10 * time.Minute).UnixMilli()}, nil
	}
	return nil, nil
}

func (m *browserLibrary) RegisterSource(_ context.Context, in store.SourceInput) (int64, error) {
	host := strings.Repeat("technical-", 5) + "blog.example"
	want := store.SourceInput{Name: "Инфраструктура " + strings.Repeat("Development", 12), Host: host,
		HomeURL: "https://" + host + "/team/", PathPrefix: "/team/", Question: "Как проверяют свежесть?",
		FeedURL: "https://" + host + "/path-marker/rss?lang=ru", IntervalMinutes: 30}
	if m.kind == "corpus" {
		id := strings.TrimSuffix(strings.TrimPrefix(in.Host, "feed-"), ".example")
		want = store.SourceInput{Name: "Раздел " + id + strings.Repeat("длинноеназвание", 12), Host: "feed-" + id + ".example",
			HomeURL: "https://" + in.Host + "/", PathPrefix: "/team/", FeedURL: "https://" + in.Host + "/private-marker", IntervalMinutes: 30}
	}
	if m.kind == "large" || m.discovery.rule.ID != 0 || in != want {
		m.t.Error("RegisterSource: повторная запись или неверные поля источника")
		return 0, store.ErrInvalid
	}
	sub := store.Subscription{ID: 12, FeedID: 22, Revision: 1, State: "paused", URL: in.FeedURL, IntervalMinutes: 30}
	in.FeedURL = ""
	m.discovery.rule = store.SourceRule{ID: 2, Revision: 1, SourceInput: in, Subscriptions: []store.Subscription{sub}}
	return 2, nil
}

func (m *browserLibrary) ChangeSubscription(_ context.Context, id, revision int64, action string, now int64) error {
	d := &m.discovery
	if len(d.rule.Subscriptions) == 0 || id != 12 || now != m.now.UnixMilli() {
		m.t.Errorf("ChangeSubscription: неожиданная подписка %d или время %d", id, now)
		return store.ErrInvalid
	}
	sub := &d.rule.Subscriptions[0]
	if m.kind == "empty" && !d.stale && sub.Revision == 2 && revision == 1 && action == "enable" {
		d.stale = true
		return store.ErrConflict
	}
	if revision != sub.Revision {
		m.t.Errorf("ChangeSubscription: ожидалась ревизия %d, получена %d", sub.Revision, revision)
		return store.ErrInvalid
	}
	switch {
	case action == "enable" && revision == 1:
		sub.State = "priming"
	case action == "pause" && revision == 2 && (d.stale || m.kind == "corpus"):
		sub.State = "paused"
	case action == "retire" && (m.kind == "empty" && revision == 3 || m.kind == "corpus" && revision == 4):
		sub.State = "retired"
	default:
		m.t.Errorf("ChangeSubscription: неожиданное действие %s с ревизией %d", action, revision)
		return store.ErrInvalid
	}
	sub.Revision++
	return nil
}

func (m *browserLibrary) AttachFeed(_ context.Context, id, revision int64, raw string, minutes int) error {
	rule := &m.discovery.rule
	if id != 2 || revision != rule.Revision || minutes != 30 || len(rule.Subscriptions) == 0 {
		m.t.Errorf("AttachFeed: источник %d, ревизия %d, интервал %d", id, revision, minutes)
		return store.ErrInvalid
	}
	sub := &rule.Subscriptions[0]
	switch {
	case m.kind == "corpus" && revision == 1 && sub.Revision == 3 && raw == sub.URL+"/2":
		rule.Subscriptions = append(rule.Subscriptions, store.Subscription{ID: 13, FeedID: 23, Revision: 1, State: "paused", URL: raw, IntervalMinutes: 30})
	case sub.State == "retired" && raw == sub.URL:
		sub.State = "paused"
		sub.Revision++
	default:
		m.t.Error("AttachFeed: неожиданный адрес или состояние подписки")
		return store.ErrInvalid
	}
	rule.Revision++
	return nil
}

func (m *browserLibrary) UpdateSource(_ context.Context, id, revision int64, in store.SourceInput, now int64) error {
	rule := &m.discovery.rule
	want := rule.SourceInput
	want.Question = "Что изменилось?"
	if m.kind != "corpus" || id != 2 || revision != 2 || rule.Revision != revision || in != want || now != m.now.UnixMilli() {
		m.t.Errorf("UpdateSource: неожиданные поля источника %d, ревизия %d", id, revision)
		return store.ErrInvalid
	}
	rule.SourceInput = in
	rule.Revision++
	return nil
}

func (m *browserLibrary) SetFeedInterval(_ context.Context, id, revision int64, minutes int) error {
	rule := &m.discovery.rule
	if id != 22 || rule.Revision != 3 || revision != 3 || rule.Subscriptions[0].Revision != revision || minutes != 45 {
		m.t.Errorf("SetFeedInterval: лента %d, ревизия %d, интервал %d", id, revision, minutes)
		return store.ErrInvalid
	}
	rule.Subscriptions[0].IntervalMinutes = minutes
	rule.Subscriptions[0].Revision++
	return nil
}

func (m *browserLibrary) UnblockFeed(context.Context, int64, int64) error {
	m.t.Error("неожиданный вызов UnblockFeed")
	return store.ErrInvalid
}

func discoveryTitle(n int) string {
	return fmt.Sprintf("Статья %d %s", n, strings.Repeat("Тест", 32))
}

func (m *browserLibrary) Inbox(_ context.Context, f store.InboxFilter) (store.InboxPage, error) {
	page := store.InboxPage{Page: 1}
	if m.kind != "corpus" {
		return page, nil
	}
	sub := store.LibrarySubscription{ID: 1, Name: "Инфраструктура"}
	page.Subscriptions = []store.LibrarySubscription{sub}
	seen := m.now.UnixMilli()
	numbers := []int{32, 31, 1}
	if f.Query == "31" && f.SubscriptionID == 1 {
		numbers = []int{31}
	} else if f.Query != "" || f.SubscriptionID != 0 {
		return page, nil
	}
	for _, n := range numbers {
		item := store.Discovery{ID: int64(n), URL: articleURL(n), Title: discoveryTitle(n), Supported: true, Decision: "new",
			FirstSeen: seen, LastSeen: seen, Origins: sub.Name, Feeds: []store.DiscoveryOrigin{{LibrarySubscription: sub, FirstSeen: seen, LastSeen: seen}}}
		switch {
		case n == 1 || n == 31 && m.discovery.action31 == "save":
			a, err := source.Resolve(item.URL)
			if err != nil {
				return page, err
			}
			item.ArticleID, item.Local, item.Decision = a.ArticleID(), n == 1, "saved"
		case n == 31 && m.discovery.action31 == "skip" || n == 32 && m.discovery.skipped32:
			item.Decision = "skipped"
		}
		if f.State == "all" || f.State == item.Decision {
			page.Items = append(page.Items, item)
		}
	}
	return page, nil
}

func (m *browserLibrary) DecideDiscovery(_ context.Context, id int64, expected, action string, now int64) error {
	d := &m.discovery
	if m.kind != "corpus" || now != m.now.UnixMilli() || d.skipped32 {
		m.t.Errorf("DecideDiscovery: неожиданный вызов для находки %d", id)
		return store.ErrInvalid
	}
	// spa-session пропускает первую находку в отдельном наборе corpus.
	if id == 32 && d.action31 == "" && expected == "new" && action == "skip" {
		d.skipped32 = true
		return nil
	}
	steps := map[string][2]string{"": {"new", "skip"}, "skip": {"skipped", "restore"}, "restore": {"new", "save"}}
	if next, ok := steps[d.action31]; id != 31 || !ok || next != [2]string{expected, action} {
		m.t.Errorf("DecideDiscovery: неожиданный вызов %d %s %s после %q", id, expected, action, d.action31)
		return store.ErrInvalid
	}
	if action == "save" {
		a, err := source.Resolve(articleURL(31))
		if err != nil {
			return err
		}
		if m.cards[a.ArticleID()] != nil {
			m.t.Error("DecideDiscovery: статья 31 уже в библиотеке")
			return store.ErrConflict
		}
		card := m.cards[a.ArticleID()]
		if card == nil {
			card = m.add(a)
			card.Origin, card.Meta.Title = "inbox", discoveryTitle(31)
		}
		card.Subscriptions = []store.LibrarySubscription{{ID: 1, Name: "Инфраструктура"}}
	}
	d.action31 = action
	return nil
}
