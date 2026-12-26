package source

import (
	"net/url"
	"regexp"
	"strings"
	"time"

	"golang.org/x/net/html"
)

var xakepPath = regexp.MustCompile(`^/([0-9]{4}/[0-9]{2}/[0-9]{2})/([\pL\pN_-]+)/?$`)

func parseXakep(u url.URL) (string, string) {
	if u.Host != "xakep.ru" {
		return "", ""
	}
	m := xakepPath.FindStringSubmatch(u.Path)
	if m == nil {
		return "", ""
	}
	date, err := time.Parse("2006/01/02", m[1])
	if err != nil || date.Year() < 1 {
		return "", ""
	}
	key := m[1] + "/" + strings.ToLower(m[2])
	return key, "/" + (&url.URL{Path: key}).EscapedPath() + "/"
}

func xakepPaywall(n *html.Node) bool {
	return attr(n, "id") == "xakepcut" || class(n, "xakepcut") || class(n, "paycut")
}

func extractXakep(p page) (Document, error) {
	article := first(p.root, func(n *html.Node) bool { return n.Data == "article" && class(n, "entry") })
	if article == nil {
		return Document{}, nil
	}
	prune(article, func(n *html.Node) bool {
		return attr(n, "id") == "current_issue_box" || class(n, "x-shelf") || class(n, "sharedaddy") || class(n, "related-posts")
	})
	body := first(article, func(n *html.Node) bool {
		return class(n, "entry__content") || class(n, "entry-content") || class(n, "post-content")
	})
	if body == nil {
		return Document{}, nil
	}
	author := first(article, func(n *html.Node) bool {
		return class(n, "meta__authors") || token(attr(n, "rel"), "author") || class(n, "entry-author")
	})
	m := Metadata{Title: takeTitle(article), Author: text(author), PublishedAt: published(p.root, article), ModifiedAt: timestamp(meta(p.root, "article:modified_time"))}
	if m.Title == "" {
		m.Title = meta(p.root, "og:title")
	}
	if m.Author == "" {
		m.Author = meta(p.root, "author")
	}
	if !hasText(body) {
		return Document{}, nil
	}
	cover := first(article, func(n *html.Node) bool { return n.Data == "figure" && class(n, "entry__cover") })
	if cover != nil && !containsNode(cover, body) && !containsNode(body, cover) {
		cover.Parent.RemoveChild(cover)
		body.InsertBefore(cover, body.FirstChild)
	}
	metadataBytes := 0
	for n := range article.Descendants() {
		if n.Type != html.ElementNode || n.Data != "a" {
			continue
		}
		for parent := range n.Ancestors() {
			if class(parent, "tags") {
				if tag := text(n); tag != "" {
					metadataBytes += len(tag)
					if metadataBytes > maxValue {
						return Document{}, ErrHTMLLimit
					}
					m.Labels = append(m.Labels, tag)
				}
				break
			}
		}
	}
	return Document{Meta: m, Body: body}, nil
}
