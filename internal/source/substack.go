package source

import (
	"encoding/json"
	"net/url"
	"strings"

	"golang.org/x/net/html"
)

func substackPostRoot(root *html.Node) bool {
	return root.Data == "article" && class(root, "newsletter-post") && first(root, func(n *html.Node) bool {
		return class(n, "dt-post-body")
	}) != nil
}

func substackBody(n *html.Node) bool {
	return class(n, "body") && class(n, "markup") && class(n.Parent, "available-content") && class(n.Parent.Parent, "dt-post-body")
}

func substackTitle(root *html.Node) *html.Node {
	body := uniqueElement(root, substackBody)
	title := uniqueElement(root, func(n *html.Node) bool {
		if n.Data != "h1" {
			return false
		}
		// Заголовки разделов остаются в тексте для Markdown и режима чтения.
		return class(n, "post-title") || !class(n, "header-anchor-post") || !containsNode(body, n)
	})
	if title == nil || !class(title, "post-title") || !class(title.Parent, "post-header") {
		return nil
	}
	return title
}

func prepareSubstackBody(body *html.Node) {
	prune(body, func(n *html.Node) bool {
		switch attr(n, "data-component-name") {
		case "SubscribeWidget", "EmbeddedPublicationToDOMWithSubscribe":
			return true
		case "CaptionedButtonToDOM", "ButtonCreateButton":
			u, err := url.Parse(attr(firstTag(n, "a"), "href"))
			return err == nil && u.Query().Get("action") == "share"
		}
		if n.Data != "img" {
			return false
		}
		// Оставляем ссылку на другую публикацию, но не её миниатюру.
		for parent := n.Parent; parent != body; parent = parent.Parent {
			if attr(parent, "data-component-name") == "DigestPostEmbed" {
				return true
			}
		}
		// Передаём оригинал обычному отбору genericImage, не декодируя путь CDN.
		var image struct {
			Src string `json:"src"`
		}
		raw := attr(n, "data-attrs")
		if raw != "" && !hasAttr(n, "data-original") && json.Unmarshal([]byte(raw), &image) == nil &&
			strings.HasPrefix(image.Src, "https://") {
			n.Attr = append(n.Attr, html.Attribute{Key: "data-original", Val: image.Src})
		}
		return false
	})
}

// В available-content может быть и длинный анонс платной публикации.
func verifySubstackAccess(p page) error {
	free := false
	for _, raw := range p.jsonLD {
		var post struct {
			Type string `json:"@type"`
			URL  string `json:"url"`
			Free *bool  `json:"isAccessibleForFree"`
		}
		if json.Unmarshal([]byte(raw), &post) != nil ||
			(post.Type != "NewsArticle" && post.Type != "Article" && post.Type != "BlogPosting") {
			continue
		}
		if post.URL == "" || !p.addr.matches(post.URL) {
			return ErrMismatchedID
		}
		if post.Free == nil {
			return ErrNoContent
		}
		if !*post.Free {
			return ErrPaywall
		}
		free = true
	}
	if !free {
		return ErrNoContent
	}
	return nil
}
