package store

import (
	"errors"
	"strings"
	"testing"

	"github.com/jtprogru/afterlink/internal/source"
)

func TestGenericDiscoveryIdentity(t *testing.T) {
	const raw = "https://notes.example/posts/Storage"
	a, err := source.Resolve(raw)
	rootOK(t, err)
	legacy, identity := "url:"+raw, ArticleIdentity(a)
	if keys := LegacyKeys(a, raw); len(keys) != 1 || !keys[legacy] {
		t.Errorf("прежние ключи: %v", keys)
	}
	for _, suffix := range []string{"/", "?utm_source=rss", "#section"} {
		other := raw + suffix
		if LegacyDiscovery(a, "url:"+other, other) || LegacyDiscovery(a, legacy, other) || LegacyDiscovery(a, "url:"+other, raw) || len(LegacyKeys(a, other)) != 0 {
			t.Errorf("принят псевдоним %q", other)
		}
		if (Discovery{URL: other}).SupportsIdentity(identity) {
			t.Errorf("принята подмена адреса %q", other)
		}
	}
	d := Discovery{URL: raw, ArticleID: a.ArticleID()}
	if d.SupportsIdentity(legacy) || !d.SupportsIdentity(identity) || d.SupportsIdentity(identity+"1") {
		t.Error("неверная проверка ключа связанной находки")
	}
	d.ArticleID = "other"
	if d.SupportsIdentity(identity) {
		t.Error("принята чужая связь")
	}
}

func TestLegacyDiscoveryKeys(t *testing.T) {
	for _, raw := range []string{
		"https://business.habr.com/ru/publications/620?from=rss",
		"https://www.toptal.com/developers/android/example-post/?from=rss",
		"https://stackabuse.com/example-post",
		"https://www.atlassian.com/blog/bitbucket/example-post/?utm_source=rss",
		"https://www.reddit.com/r/Example/comments/1abcdef/example_post/",
	} {
		a, err := source.Resolve(raw)
		rootOK(t, err)
		keys := LegacyKeys(a, raw)
		base := "url:" + strings.TrimSuffix(a.URL, "/")
		if !keys["url:"+raw] || !keys[base] || !keys[base+"/"] || !(Discovery{URL: raw}).SupportsIdentity("url:"+raw) {
			t.Error(raw, keys)
		}
	}
	const raw = "https://habr.com/ru/articles/42/"
	if (Discovery{URL: raw}).SupportsIdentity("url:" + raw) {
		t.Fatal("принят прежний ключ у давнего адаптера")
	}
}

func TestFeedCandidateIdentity(t *testing.T) {
	raw := "https://notes.example/" + strings.Repeat("a", 3000)
	a, err := source.Resolve(raw)
	rootOK(t, err)
	item := FeedCandidate{Address: a, URL: raw, Identity: ArticleIdentity(a)}
	item.Digest = identityDigest(item.Identity)
	item.Key = "link:" + item.Digest
	rootOK(t, item.ValidateIdentity())
	wrongLink, wrongURL, wrongIdentity := item, item, item
	wrongLink.Key = "link:" + identityDigest("url:"+raw)
	wrongURL.URL += "#section"
	wrongIdentity.Key = "guid:post"
	wrongIdentity.Identity += "1"
	wrongIdentity.Digest = identityDigest(wrongIdentity.Identity)
	for _, invalid := range []FeedCandidate{wrongLink, wrongURL, wrongIdentity} {
		if err := invalid.ValidateIdentity(); !errors.Is(err, ErrConflict) {
			t.Fatal("подмена ключа или адреса", err)
		}
	}
}
