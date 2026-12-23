package source

import (
	"net/url"
	"regexp"
	"strings"

	"golang.org/x/net/html"
)

var (
	mediumHost = regexp.MustCompile(`^(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)?medium\.com$`)
	mediumPath = regexp.MustCompile(`^(/(?:@?[\pL\pN_-][\pL\pN_.-]*/)?(?:[\pL\pN_.-]+-)?)([a-fA-F0-9]{12})/?$`)
)

func parseMedium(u url.URL) (string, string) {
	if !mediumHost.MatchString(u.Host) {
		return "", ""
	}
	m := mediumPath.FindStringSubmatch(u.Path)
	if m == nil {
		return "", ""
	}
	key := strings.ToLower(m[2])
	return key, (&url.URL{Path: m[1] + key}).EscapedPath()
}

func mediumPaywall(n *html.Node) bool {
	for _, key := range []string{"id", "class", "data-testid"} {
		if strings.Contains(strings.ToLower(attr(n, key)), "paywall") {
			return true
		}
	}
	return false
}

func mediumAuthor(n *html.Node) bool {
	return attr(n, "data-testid") == "authorName" || token(attr(n, "rel"), "author")
}

func extractMedium(p page) (Document, error) {
	article := firstTag(p.root, "article")
	if article == nil {
		return Document{}, nil
	}
	m := Metadata{Title: takeTitle(article), Author: meta(p.root, "author"), PublishedAt: published(p.root, article), ModifiedAt: timestamp(meta(p.root, "article:modified_time"))}
	if m.Title == "" {
		m.Title = meta(p.root, "og:title")
	}
	if m.Author == "" {
		m.Author = text(first(article, mediumAuthor))
	}
	prune(article, func(n *html.Node) bool {
		switch attr(n, "data-testid") {
		case "storyPublishDate", "storyReadTime", "storyActions", "byline":
			return true
		}
		return n.Data == "header" || n.Data == "footer" || n.Data == "h1" || n.Data == "time" || n.Data == "article" || mediumAuthor(n)
	})
	body := first(article, func(n *html.Node) bool {
		return attr(n, "data-field") == "body" || attr(n, "itemprop") == "articleBody"
	})
	if body == nil {
		body = &html.Node{Type: html.ElementNode, Data: "div"}
		var sections []*html.Node
		for n := range article.Descendants() {
			if n.Type == html.ElementNode && n.Data == "section" {
				sections = append(sections, n)
			}
		}
		for _, section := range sections {
			if containsNode(article, section) {
				section.Parent.RemoveChild(section)
				body.AppendChild(section)
			}
		}
	}
	for n := range body.Descendants() {
		if n.Type == html.ElementNode && n.Data == "img" && hasAttr(n, "data-src") {
			n.Attr = []html.Attribute{{Key: "src", Val: attr(n, "data-src")}, {Key: "alt", Val: attr(n, "alt")}}
		}
	}
	return Document{Meta: m, Body: body}, nil
}
