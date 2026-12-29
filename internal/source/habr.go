package source

import (
	"encoding/json"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"golang.org/x/net/html"
)

var (
	habrPath         = regexp.MustCompile(`^(/(?:ru|en)/(?:companies/[a-zA-Z0-9_-]+/)?articles/)([0-9]+)/?$`)
	habrBusinessPath = regexp.MustCompile(`^(/ru/publications/)([0-9]+)/?$`)
)

func parseHabr(u url.URL) (string, string) {
	if u.Host != "habr.com" {
		return "", ""
	}
	return habrAddress(habrPath.FindStringSubmatch(u.Path))
}

func parseHabrBusiness(u url.URL) (string, string) {
	if u.Host != "business.habr.com" {
		return "", ""
	}
	return habrAddress(habrBusinessPath.FindStringSubmatch(u.Path))
}

func habrAddress(m []string) (string, string) {
	if m == nil {
		return "", ""
	}
	id, err := strconv.ParseInt(m[2], 10, 64)
	if err != nil || id < 1 {
		return "", ""
	}
	key := strconv.FormatInt(id, 10)
	return key, m[1] + key + "/"
}

func habrTopics(m Metadata) []string {
	topics := make([]string, 0, len(m.Hubs))
	for _, hub := range m.Hubs {
		topics = append(topics, strings.TrimSuffix(strings.TrimSpace(hub), " *"))
	}
	return topics
}

func habrModified(p page) string {
	for _, raw := range p.jsonLD {
		var item struct {
			Type     string          `json:"@type"`
			URL      json.RawMessage `json:"url"`
			Modified string          `json:"dateModified"`
		}
		if json.Unmarshal([]byte(raw), &item) != nil || item.Type != "Article" {
			continue
		}
		if item.URL != nil {
			var address string
			if json.Unmarshal(item.URL, &address) != nil || !p.addr.matches(address) {
				continue
			}
		}
		if value := timestamp(item.Modified); value != "" {
			return value
		}
	}
	return ""
}

func extractHabr(p page) (Document, error) {
	root := p.root
	prune(root, func(n *html.Node) bool { return class(n, "tm-comments") || class(n, "tm-ad-banner") })
	body := first(root, func(n *html.Node) bool { return attr(n, "id") == "post-content-body" })
	if body == nil {
		body = first(root, func(n *html.Node) bool { return class(n, "tm-article-body") })
	}
	m := Metadata{Title: takeTitle(root), PublishedAt: published(root, root), ModifiedAt: habrModified(p)}
	seen := make(map[string]bool)
	metadataBytes := 0
	for n := range root.Descendants() {
		if n.Type != html.ElementNode {
			continue
		}
		switch {
		case class(n, "tm-user-info__username") && m.Author == "":
			m.Author = text(n)
		case class(n, "tm-article-complexity__label") && m.Complexity == "":
			m.Complexity = text(n)
		case class(n, "tm-hubs-list__link"), class(n, "tm-publication-hub__link"):
			if class(n, "tm-publication-hub__link") {
				n = firstTag(n, "span")
			}
			if value := text(n); value != "" {
				metadataBytes += len(value)
				m.Hubs = append(m.Hubs, value)
			}
		case class(n, "publication-label"):
			for parent := range n.Ancestors() {
				if class(parent, "tm-article-labels") {
					if label := text(n); label != "" && !seen[label] {
						metadataBytes += len(label)
						seen[label] = true
						m.Labels = append(m.Labels, label)
					}
					break
				}
			}
		}
		if metadataBytes > maxValue {
			return Document{}, ErrHTMLLimit
		}
	}
	return Document{Meta: m, Body: body}, nil
}
