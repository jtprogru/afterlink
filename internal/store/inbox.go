package store

import "github.com/jtprogru/afterlink/internal/source"

// NextDecision проверяет действие до чтения находки.
func NextDecision(expected, action string) (string, error) {
	switch {
	case action == "save" && (expected == "new" || expected == "skipped"):
		return "saved", nil
	case action == "skip" && expected == "new":
		return "skipped", nil
	case action == "restore" && expected == "skipped":
		return "new", nil
	default:
		return "", ErrInvalid
	}
}

// ValidReaction принимает только явный выбор, включая снятие отметки.
func ValidReaction(value string) bool {
	return value == "none" || value == "like" || value == "dislike"
}

type InboxFilter struct {
	Query, State, Sort, Reaction string
	SubscriptionID               int64
	Page, Size                   int
	WithOrigins                  bool
}

// PageSize сохраняет размер страниц старых ссылок без size.
func (f InboxFilter) PageSize() int {
	switch f.Size {
	case 0:
		return 20
	case 10, 20, 25, 50:
		return f.Size
	default:
		return 0
	}
}

type DiscoveryOrigin struct {
	LibrarySubscription
	FirstSeen, LastSeen int64
}

type Discovery struct {
	OriginRemoved                                      bool
	Feeds                                              []DiscoveryOrigin
	ID, FirstSeen, LastSeen                            int64
	URL, Title, Author, PublishedAt, Decision, Origins string
	Reaction                                           string
	ArticleID                                          source.ArticleID
	Supported, Local                                   bool
}

// SupportsIdentity распознаёт старую находку и в режиме только для чтения.
func (d Discovery) SupportsIdentity(identity string) bool {
	a, err := source.Resolve(d.URL)
	return err == nil && d.matchesIdentity(a, identity)
}

func (d Discovery) matchesIdentity(a source.Address, identity string) bool {
	if a.IsGeneric() && d.URL != a.URL {
		return false
	}
	if d.ArticleID != "" {
		return identity == ArticleIdentity(a) && d.ArticleID == a.ArticleID()
	}
	return identity == ArticleIdentity(a) || LegacyDiscovery(a, identity, d.URL)
}

type InboxPage struct {
	Items           []Discovery
	Subscriptions   []LibrarySubscription
	Page            int
	More, Reactions bool
}
