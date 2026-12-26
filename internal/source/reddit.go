package source

import (
	"net/url"
	"regexp"
	"strings"

	"golang.org/x/net/html"
)

var redditPath = regexp.MustCompile(`^/r/[A-Za-z0-9_]+/comments/([A-Za-z0-9]{1,13})/[\pL\pN_-]+/?$`)

func parseReddit(u url.URL) (string, string) {
	if u.Host != "www.reddit.com" {
		return "", ""
	}
	m := redditPath.FindStringSubmatch(u.Path)
	query, err := url.ParseQuery(u.RawQuery)
	if m == nil || err != nil {
		return "", ""
	}
	for key := range query {
		switch key {
		case "utm_source", "utm_medium", "utm_campaign", "utm_content", "utm_term", "share_id":
		default:
			return "", ""
		}
	}
	return strings.ToLower(m[1]), strings.TrimSuffix(u.EscapedPath(), "/") + "/"
}

var redditRemoved = regexp.MustCompile(`(?i)^\[\s*(?:deleted|removed(?: by .+)?)\s*\]$|^sorry, this post (?:was|has been) (?:removed|deleted)\b`)

func extractReddit(p page) (Document, error) {
	root := p.root
	prune(root, func(n *html.Node) bool {
		switch n.Data {
		case "shreddit-comment", "shreddit-comment-tree", "shreddit-feed", "shreddit-post-recommendations":
			return true
		}
		return class(n, "comments") || class(n, "recommendations")
	})
	if firstTag(root, "main") != nil {
		root = uniqueElement(root, func(n *html.Node) bool { return n.Data == "main" })
		if root == nil {
			return Document{}, nil
		}
	}
	post := uniqueElement(root, func(n *html.Node) bool { return n.Data == "shreddit-post" })
	if post == nil || attr(post, "id") != "t3_"+p.addr.ExternalKey {
		return Document{}, nil
	}
	for _, flag := range []string{"removed", "deleted", "is-removed", "is-deleted"} {
		if hasAttr(post, flag) && attr(post, flag) != "false" {
			return Document{}, nil
		}
	}
	m := Metadata{
		Title:       strings.TrimSpace(attr(post, "post-title")),
		Author:      strings.TrimSpace(attr(post, "author")),
		PublishedAt: timestamp(attr(post, "created-timestamp")),
	}
	if m.Title == "" {
		m.Title = text(uniqueElement(post, func(n *html.Node) bool { return n.Parent == post && n.Data == "h1" }))
	}
	if redditRemoved.MatchString(m.Title) {
		return Document{}, nil
	}
	var body *html.Node
	for slot := range post.ChildNodes() {
		if attr(slot, "slot") != "text-body" {
			continue
		}
		if body != nil {
			return Document{}, nil
		}
		body = slot
		if !class(slot, "md") {
			body = uniqueElement(slot, func(n *html.Node) bool { return class(n, "md") })
		}
		if value := text(body); value == "" || redditRemoved.MatchString(value) {
			return Document{}, nil
		}
	}
	if attr(post, "post-type") == "link" {
		link := redditLink(attr(post, "content-href"))
		if link == nil {
			return Document{}, nil
		}
		if body == nil {
			body = &html.Node{Type: html.ElementNode, Data: "div"}
		}
		body.AppendChild(link)
	}
	return Document{Meta: m, Body: body}, nil
}

var redditLinkHost = regexp.MustCompile(`^(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}$`)

func redditLink(raw string) *html.Node {
	u, err := articleURL(raw)
	if err != nil || u.Scheme != "https" || u.RawQuery != "" || len(u.String()) > maxURL {
		return nil
	}
	if len(u.Host) > 253 || !redditLinkHost.MatchString(u.Host) || u.Host == "reddit.com" || strings.HasSuffix(u.Host, ".reddit.com") {
		return nil
	}
	switch u.Host[strings.LastIndexByte(u.Host, '.')+1:] {
	case "localhost", "localdomain", "local", "internal", "intranet", "lan", "home", "arpa", "onion", "invalid":
		return nil
	}
	link := &html.Node{Type: html.ElementNode, Data: "a", Attr: []html.Attribute{{Key: "href", Val: raw}}}
	link.AppendChild(&html.Node{Type: html.TextNode, Data: raw})
	return link
}
