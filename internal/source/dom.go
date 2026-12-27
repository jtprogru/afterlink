package source

import (
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/net/html"
)

func attr(n *html.Node, key string) string {
	if n != nil {
		for _, a := range n.Attr {
			if a.Key == key {
				return a.Val
			}
		}
	}
	return ""
}

func hasAttr(n *html.Node, key string) bool {
	for _, a := range n.Attr {
		if a.Key == key {
			return true
		}
	}
	return false
}

func token(s, word string) bool {
	for part := range strings.FieldsSeq(s) {
		if strings.EqualFold(part, word) {
			return true
		}
	}
	return false
}

func class(n *html.Node, name string) bool { return token(attr(n, "class"), name) }

func first(root *html.Node, match func(*html.Node) bool) *html.Node {
	for n := range root.Descendants() {
		if n.Type == html.ElementNode && match(n) {
			return n
		}
	}
	return nil
}

func uniqueElement(root *html.Node, match func(*html.Node) bool) *html.Node {
	var found *html.Node
	for n := range root.Descendants() {
		if n.Type == html.ElementNode && match(n) {
			if found != nil {
				return nil
			}
			found = n
		}
	}
	return found
}

func firstTag(root *html.Node, tag string) *html.Node {
	return first(root, func(n *html.Node) bool { return n.Data == tag })
}

func text(n *html.Node) string {
	if n == nil {
		return ""
	}
	var b strings.Builder
	for c := range n.Descendants() {
		if c.Type != html.TextNode {
			continue
		}
		for part := range strings.FieldsSeq(c.Data) {
			if b.Len() > 0 {
				b.WriteByte(' ')
			}
			b.WriteString(part)
		}
	}
	return b.String()
}

func meta(root *html.Node, name string) string {
	n := first(root, func(n *html.Node) bool {
		return n.Data == "meta" && (strings.EqualFold(attr(n, "property"), name) || strings.EqualFold(attr(n, "name"), name))
	})
	return strings.TrimSpace(attr(n, "content"))
}

var zone = regexp.MustCompile(`(?:Z|[+-](?:[01][0-9]|2[0-3]):[0-5][0-9])$`)

func timestamp(value string) string {
	t, err := time.Parse(time.RFC3339, value)
	if err != nil || t.Year() == 0 || !zone.MatchString(value) {
		return ""
	}
	return t.Format(time.RFC3339Nano)
}

func published(page, article *html.Node) string {
	value := meta(page, "article:published_time")
	if value == "" {
		value = attr(first(article, func(n *html.Node) bool { return n.Data == "time" && hasAttr(n, "datetime") }), "datetime")
	}
	if len(value) == len(time.DateOnly) {
		value += "T00:00:00Z"
	}
	return timestamp(value)
}

func prune(root *html.Node, drop func(*html.Node) bool) {
	for n := root.FirstChild; n != nil; {
		next := n.NextSibling
		if n.Type == html.CommentNode || n.Type == html.ElementNode && drop(n) {
			root.RemoveChild(n)
		} else if n.FirstChild != nil {
			prune(n, drop)
		}
		n = next
	}
}

var hiddenStyle = regexp.MustCompile(`(?i)(?:^|;)\s*(?:display\s*:\s*none|visibility\s*:\s*hidden|content-visibility\s*:\s*hidden)\b`)

func unwanted(n *html.Node) bool {
	switch n.Data {
	case "nav", "aside", "script", "style", "form", "iframe", "noscript", "template", "object", "embed", "svg", "math", "button", "input", "textarea", "select", "canvas", "base", "title", "audio", "video", "source", "track", "dialog", "xmp", "plaintext":
		return true
	}
	return n.Namespace != "" || hasAttr(n, "hidden") || hasAttr(n, "inert") || strings.EqualFold(attr(n, "aria-hidden"), "true") || hiddenStyle.MatchString(attr(n, "style")) || class(n, "hidden") || class(n, "ad-banner") || class(n, "advertisement")
}

func safeURL(base *url.URL, raw string, image bool) string {
	if raw == "" || len(raw) > maxURL || strings.IndexFunc(raw, unsafeChar) >= 0 {
		return ""
	}
	decoded, err := url.PathUnescape(raw)
	if err != nil || !utf8.ValidString(decoded) || strings.Contains(decoded, "\\") || strings.IndexFunc(decoded, unicode.IsControl) >= 0 {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.User != nil {
		return ""
	}
	if !image && u.Scheme == "mailto" && u.Opaque != "" {
		return u.String()
	}
	if u.Opaque != "" || (u.Scheme != "" && u.Host == "") {
		return ""
	}
	if image && (strings.Contains(raw, "#") || escapedSeparator.MatchString(u.RawPath) || strings.Contains(u.Path, "%")) {
		return ""
	}
	u = base.ResolveReference(u)
	if u.Hostname() == "" || (u.Scheme != "https" && (image || u.Scheme != "http")) {
		return ""
	}
	u.Host = strings.ToLower(u.Host)
	if !image && u.Fragment != "" && u.Scheme == base.Scheme && u.Host == base.Host && u.Path == base.Path && u.RawQuery == base.RawQuery {
		return "#" + u.EscapedFragment()
	}
	value := u.String()
	if len(value) > maxURL || image && (len(value) > 4096 || u.Host != u.Hostname()) {
		return ""
	}
	return value
}

// Keep only the attributes consumed by the Markdown and reader renderers.
func cleanBody(base *url.URL, body *html.Node, generic bool) error {
	prune(body, func(n *html.Node) bool { return n.Data == "meta" || n.Data == "footer" || n.Data == "link" })
	body.Attr = nil
	size := 0
	for n := range body.Descendants() {
		size += len(n.Data)
		var image string
		if n.Type == html.ElementNode && n.Data == "img" {
			if generic {
				image = genericImage(base, n)
			} else {
				image = safeURL(base, attr(n, "src"), true)
			}
		}
		attrs := n.Attr[:0]
		for _, a := range n.Attr {
			switch {
			case n.Data == "a" && a.Key == "href":
				a.Val = safeURL(base, a.Val, false)
				if a.Val == "" {
					continue
				}
			case a.Key == "id", n.Data == "img" && a.Key == "alt", n.Data == "a" && a.Key == "title", n.Data == "ol" && a.Key == "start",
				(n.Data == "th" || n.Data == "td") && (a.Key == "scope" || a.Key == "rowspan" || a.Key == "colspan"),
				(n.Data == "code" || n.Data == "pre") && a.Key == "class":
			default:
				continue
			}
			size += len(a.Key) + len(a.Val)
			attrs = append(attrs, a)
		}
		if image != "" {
			attrs = append(attrs, html.Attribute{Key: "src", Val: image})
			size += len("src") + len(image)
		}
		n.Attr = attrs
		if size > maxHTML {
			return ErrHTMLLimit
		}
	}
	return nil
}

func containsNode(root, n *html.Node) bool {
	for ; n != nil; n = n.Parent {
		if n == root {
			return true
		}
	}
	return false
}

func takeTitle(root *html.Node) string {
	h := firstTag(root, "h1")
	if h == nil {
		return ""
	}
	h.Parent.RemoveChild(h)
	return text(h)
}

func hasText(root *html.Node) bool {
	for n := range root.Descendants() {
		if n.Type == html.TextNode && strings.TrimSpace(n.Data) != "" {
			return true
		}
	}
	return false
}
