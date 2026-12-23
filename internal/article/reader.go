package article

import (
	"errors"
	"html/template"
	"net/url"
	"regexp"
	"strings"

	"golang.org/x/net/html"
)

// Reader rebuilds a fragment from the extracted body. Only the server's
// mapping for the selected HTML revision can supply an image path.
func Reader(body *html.Node, assets map[string]string) (template.HTML, error) {
	if body == nil {
		return "", errors.New("нет текста статьи")
	}
	r := reader{assets: assets}
	root := &html.Node{Type: html.DocumentNode}
	r.append(root, body)
	var out readerOutput
	if err := html.Render(&out, root); err != nil {
		return "", err
	}
	return template.HTML(out.text.String()), nil
}

type readerOutput struct{ text strings.Builder }

func (out *readerOutput) Write(p []byte) (int, error) {
	if len(p) > 32<<20-out.text.Len() {
		return 0, errors.New("превышен размер текста для чтения")
	}
	return out.text.Write(p)
}

type reader struct {
	assets map[string]string
	lazy   bool
}

func (r *reader) append(parent, n *html.Node) {
	switch n.Type {
	case html.TextNode:
		parent.AppendChild(&html.Node{Type: html.TextNode, Data: n.Data})
		return
	case html.DocumentNode:
	case html.ElementNode:
		if n.Namespace != "" {
			return
		}
		tag := n.Data
		switch tag {
		case "head", "script", "style", "svg", "math", "object", "iframe", "template", "noscript",
			"form", "button", "textarea", "select", "video", "audio", "canvas":
			return
		case "h1":
			tag = "h2"
		case "p", "div", "span", "br", "hr", "h2", "h3", "h4", "h5", "h6", "ul", "ol", "li", "dl", "dt", "dd",
			"blockquote", "pre", "code", "kbd", "samp", "strong", "b", "em", "i", "u", "s", "del", "ins", "small",
			"sub", "sup", "mark", "abbr", "a", "figure", "figcaption", "img", "details", "summary", "table",
			"caption", "thead", "tbody", "tfoot", "tr", "th", "td":
		default:
			tag = "" // Unwrap unsupported containers, preserving the article text.
		}
		if tag != "" {
			child := &html.Node{Type: html.ElementNode, Data: tag}
			r.attributes(child, n)
			parent.AppendChild(child)
			parent = child
		}
	default:
		return
	}
	for c := range n.ChildNodes() {
		r.append(parent, c)
	}
}

var localImagePath = regexp.MustCompile(`^(/[a-zA-Z0-9_-]+)+(\.[a-zA-Z0-9_-]+)*$`)

func (r *reader) attributes(dst, src *html.Node) {
	set := func(key, value string) {
		dst.Attr = append(dst.Attr, html.Attribute{Key: key, Val: value})
	}
	keep := func(key string) {
		if value := markdownAttr(src, key); value != "" {
			set(key, value)
		}
	}
	if id := markdownAttr(src, "id"); id != "" {
		set("id", "section-"+id)
	}
	switch dst.Data {
	case "pre", "table":
		set("tabindex", "0")
	case "ol":
		keep("start")
	case "th", "td":
		keep("colspan")
		keep("rowspan")
		if dst.Data == "th" {
			keep("scope")
		}
	case "a":
		keep("title")
		href := markdownAttr(src, "href")
		if fragment, ok := strings.CutPrefix(href, "#"); ok {
			set("href", "#section-"+fragment)
		} else if readerLink(href) {
			set("href", href)
			set("rel", "noopener noreferrer")
			set("target", "_blank")
		}
	case "img":
		alt := strings.TrimSpace(markdownAttr(src, "alt"))
		source := markdownAttr(src, "src")
		path := r.assets[source]
		if source == "" || !localImagePath.MatchString(path) {
			dst.Data = "span"
			set("class", "missing-image")
			if alt == "" {
				alt = "Изображение недоступно локально"
			}
			dst.AppendChild(&html.Node{Type: html.TextNode, Data: "[ " + alt + " ]"})
			return
		}
		set("src", path)
		set("alt", alt)
		if r.lazy {
			set("loading", "lazy")
		}
		r.lazy = true
	}
}

func readerLink(href string) bool {
	u, err := url.Parse(href)
	if err != nil || u.User != nil || strings.Contains(href, `\`) {
		return false
	}
	return (u.Scheme == "http" || u.Scheme == "https") && u.Hostname() != "" ||
		u.Scheme == "mailto" && u.Opaque != ""
}
