package source

import (
	"net/url"
	"regexp"
	"strings"
	"unicode"

	"golang.org/x/net/html"
)

var (
	stackPath     = regexp.MustCompile(`^/[a-z0-9]+(-[a-z0-9]+)+/?$`)
	atlassianPath = regexp.MustCompile(`^/blog/([a-z0-9]+(?:-[a-z0-9]+)*)/([a-z0-9]+(?:-[a-z0-9]+)*)/?$`)
)

func blogURLAllowed(u url.URL) bool {
	if u.ForceQuery || u.RawPath != "" || len(u.Path) > 2048 {
		return false
	}
	params, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return false
	}
	for k := range params {
		switch k {
		case "utm_source", "utm_medium", "utm_campaign", "utm_term", "utm_content", "utm_id":
		default:
			return false
		}
	}
	return true
}

func parseStackAbuse(u url.URL) (string, string) {
	if u.Host != "stackabuse.com" || !blogURLAllowed(u) || !stackPath.MatchString(u.Path) {
		return "", ""
	}
	key := strings.Trim(u.Path, "/")
	switch key {
	case "sign-in", "sign-up", "log-in", "privacy-policy", "terms-of-service", "write-for-us", "contact-us", "about-us":
		return "", ""
	}
	return key, "/" + key + "/"
}

func parseAtlassian(u url.URL) (string, string) {
	if u.Host != "www.atlassian.com" || !blogURLAllowed(u) {
		return "", ""
	}
	m := atlassianPath.FindStringSubmatch(u.Path)
	if m == nil || m[2] == "feed" {
		return "", ""
	}
	switch m[1] {
	case "author", "category", "tag", "page", "search", "comments", "wp-json", "wp-admin":
		return "", ""
	}
	key := strings.Trim(u.Path, "/")
	return key, "/" + key
}

// verify проверяет ограничения до удаления форм и боковых панелей.
func blogPaywall(n *html.Node) bool {
	return mediumPaywall(n) || class(n, "login-required") || n.Data == "input" && strings.EqualFold(attr(n, "type"), "password")
}

func extractPublicBlog(p page) (Document, error) {
	if meta(p.root, "og:type") != "article" {
		return Document{}, nil
	}
	return extractBlog(p, "main", func(n *html.Node) bool {
		if p.addr.Adapter == "stackabuse.com" {
			return n.Data == "div" && class(n, "content")
		}
		// У Atlassian внешний post-content содержит не только саму публикацию.
		return class(n, "entry-content") && class(n, "wp-block-post-content")
	})
}

func extractBlog(p page, tag string, match func(*html.Node) bool) (Document, error) {
	canonical := uniqueElement(p.root, func(n *html.Node) bool { return n.Data == "link" && token(attr(n, "rel"), "canonical") })
	if canonical == nil || canonical.Parent.Data != "head" {
		return Document{}, nil
	}
	root := uniqueElement(p.root, func(n *html.Node) bool { return n.Data == tag })
	if root == nil {
		return Document{}, nil
	}
	title := uniqueElement(root, func(n *html.Node) bool { return n.Data == "h1" })
	body := uniqueElement(root, match)
	if title == nil || body == nil || containsNode(body, title) {
		return Document{}, nil
	}
	for n := body; n != root.Parent; n = n.Parent {
		if class(n, "excerpt") || class(n, "teaser") {
			return Document{}, nil
		}
	}
	m := blogMetadata(p, root, title)
	if !prepareBlogBody(body, false) {
		return Document{}, nil
	}
	return Document{Meta: m, Body: body}, nil
}

func blogMetadata(p page, root, title *html.Node) Metadata {
	m := Metadata{Title: text(title), Author: meta(p.root, "author"), PublishedAt: published(p.root, root), ModifiedAt: timestamp(meta(p.root, "article:modified_time"))}
	if m.Author == "" && meta(p.root, "twitter:label1") == "Written by" {
		m.Author = meta(p.root, "twitter:data1")
	}
	return m
}

func prepareBlogBody(body *html.Node, directOnly bool) bool {
	prune(body, func(n *html.Node) bool {
		return n.Data == "header" || n.Data == "footer" || class(n, "related-posts") || class(n, "comments") ||
			attr(n, "id") == "ad-lead-magnet" || class(n, "wp-block-rkv-banner") || class(n, "jp-relatedposts")
	})
	return hasBlogProse(body, directOnly)
}

// Отсев коротких анонсов, не доказательство полноты: два абзаца по 80 букв вне ссылок.
func hasBlogProse(body *html.Node, directOnly bool) bool {
	nodes := body.Descendants()
	if directOnly {
		// Без явного блока текста не собираем абзацы из вложенных карточек.
		nodes = body.ChildNodes()
	}
	paragraphs := 0
	for p := range nodes {
		if p.Type != html.ElementNode || p.Data != "p" {
			continue
		}
		if proseLetters(p, body) >= 80 {
			paragraphs++
			if paragraphs == 2 {
				return true
			}
		}
	}
	return false
}

func proseLetters(p, body *html.Node) int {
	letters := 0
texts:
	for n := range p.Descendants() {
		if n.Type != html.TextNode {
			continue
		}
		for parent := n.Parent; parent != body; parent = parent.Parent {
			if parent.Data == "a" {
				continue texts
			}
		}
		for _, r := range n.Data {
			if unicode.IsLetter(r) {
				letters++
			}
		}
	}
	return letters
}
