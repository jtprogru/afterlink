package store

import (
	"slices"
	"strings"

	"github.com/jtprogru/afterlink/internal/source"
)

// ArticleIdentity uses a typed key distinct from an unsupported URL in the inbox.
func ArticleIdentity(a source.Address) string {
	return "article:" + a.Adapter + ":" + a.ExternalKey
}

// LegacyDomains — площадки, на которых до появления адаптера находки получали ключ url:.
func LegacyDomains() []string {
	return []string{"www.toptal.com", "stackabuse.com", "www.atlassian.com", "www.reddit.com", "business.habr.com"}
}

// LegacyDiscovery проверяет прежний ключ находки после успешного source.Resolve(raw).
func LegacyDiscovery(a source.Address, identity, raw string) bool {
	if a.IsGeneric() {
		return raw == a.URL && identity == "url:"+a.URL
	}
	return slices.Contains(LegacyDomains(), a.Adapter) && identity == "url:"+raw
}

// LegacyKeys восстанавливает ключи начальной границы, где остался только отпечаток.
func LegacyKeys(a source.Address, raw string) map[string]bool {
	if a.IsGeneric() {
		if raw != a.URL {
			return nil
		}
		return map[string]bool{"url:" + raw: true}
	}
	if !slices.Contains(LegacyDomains(), a.Adapter) {
		return nil
	}
	base := "url:" + strings.TrimSuffix(a.URL, "/")
	return map[string]bool{base: true, base + "/": true, "url:" + raw: true}
}

// ArticleAddition identifies the saved article and whether it was new.
type ArticleAddition struct {
	ID       source.ArticleID
	Inserted bool
}
