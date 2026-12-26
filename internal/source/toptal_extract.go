package source

import (
	"encoding/json"
	"errors"
	"strings"

	"golang.org/x/net/html"
)

var ErrToptalID = errors.New("неоднозначный или неверный ID статьи Toptal")

func extractToptal(p page) (Document, error) {
	if meta(p.root, "og:type") != "article" {
		return Document{}, nil
	}
	article := uniqueElement(p.root, func(n *html.Node) bool {
		return n.Data == "article" && attr(n, "id") == "reading-progress-start"
	})
	if article == nil {
		return Document{}, nil
	}
	prune(article, func(n *html.Node) bool { return n.Data == "article" })
	section := uniqueElement(article, func(n *html.Node) bool {
		return n.Data == "section" && attr(n, "data-testid") == "post-content"
	})
	if section == nil {
		return Document{}, nil
	}
	body := uniqueElement(section, func(n *html.Node) bool { return n.Data == "div" && class(n, "blog_post_body") })
	title := uniqueElement(article, func(n *html.Node) bool { return n.Data == "h1" })
	if body == nil || title == nil || containsNode(section, title) {
		return Document{}, nil
	}
	m := Metadata{Title: text(title)}
	card := first(article, func(n *html.Node) bool {
		return attr(n, "data-ga-category") == "top_author_card" && attr(n, "data-ga-label") == "Author Name"
	})
	if card != nil && !containsNode(section, card) {
		m.Author = text(firstTag(card, "a"))
	}
	if err := toptalGraphMetadata(p, &m); err != nil {
		return Document{}, err
	}
	return Document{Meta: m, Body: body}, nil
}

func toptalGraphMetadata(p page, m *Metadata) error {
	seen := false
	for _, raw := range p.jsonLD {
		var data struct {
			Graph []map[string]any `json:"@graph"`
		}
		if json.Unmarshal([]byte(raw), &data) != nil {
			continue
		}
		for _, item := range data.Graph {
			if item["@type"] != "Article" {
				continue
			}
			id, _ := item["@id"].(string)
			if seen || !p.addr.matches(id) {
				return ErrToptalID
			}
			seen = true
			m.PublishedAt = toptalTimestamp(item["datePublished"])
			m.ModifiedAt = toptalTimestamp(item["dateModified"])
			author, _ := item["author"].(map[string]any)
			personID, _ := author["@id"].(string)
			if m.Author != "" || personID == "" {
				continue
			}
			for _, person := range data.Graph {
				if person["@type"] != "Person" || person["@id"] != personID {
					continue
				}
				name, _ := person["name"].(string)
				if !strings.ContainsRune(name, 0) {
					m.Author = strings.TrimSpace(name)
				}
				break
			}
		}
	}
	return nil
}

func toptalTimestamp(value any) string {
	s, _ := value.(string)
	if i := len(s) - 5; i > 0 && (s[i] == '-' || s[i] == '+') {
		s = s[:i+3] + ":" + s[i+3:]
	}
	return timestamp(s)
}
