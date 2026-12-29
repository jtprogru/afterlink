package source

import (
	"regexp"
	"slices"
	"strings"

	"golang.org/x/net/html"
)

const (
	readingAction = `(?:войдите|подпишитесь|оформите подписку)`
	readingReason = `чтобы (?:дочитать статью|продолжить чтение)`
)

var readingGate = regexp.MustCompile(`(?i)^(?:` +
	`(?:subscribe|sign in|log in) to (?:continue reading|read (?:more|the full article))|` +
	readingAction + `,? ` + readingReason + `|` + readingReason + `,? ` + readingAction + `)[.!…]?$`)

func genericPaywall(n *html.Node) bool {
	if blogPaywall(n) {
		return true
	}
	switch n.Data {
	case "p", "aside", "form", "div", "section", "a", "button", "h2", "h3":
		// Проверяем короткий призыв целиком, не ищем совпадения в тексте статьи.
		var prompt strings.Builder
		for child := range n.Descendants() {
			if child.Type == html.TextNode {
				if prompt.Len()+len(child.Data) > 256 {
					return false
				}
				prompt.WriteString(child.Data)
				prompt.WriteByte(' ')
			}
		}
		return readingGate.MatchString(strings.Join(strings.Fields(prompt.String()), " "))
	}
	return false
}

func genericBody(n *html.Node) bool {
	return token(attr(n, "itemprop"), "articleBody") || class(n, "entry-content") || class(n, "gh-content") ||
		class(n, "post-content") || class(n, "article-content") || class(n, "markdown") || class(n, "markdown-body")
}

// Врезка внутри блока статьи ссылается на собственный заголовок, а не на внешнюю панель.
func genericAside(n *html.Node) bool {
	id := attr(n, "aria-labelledby")
	if id == "" || !genericBody(n.Parent) {
		return false
	}
	var heading, paragraph bool
	for c := range n.ChildNodes() {
		if c.Type != html.ElementNode || unwanted(c) {
			continue
		}
		switch c.Data {
		case "h2", "h3", "h4", "h5", "h6":
			heading = heading || attr(c, "id") == id && hasText(c)
		case "p":
			paragraph = paragraph || hasText(c)
		}
	}
	return heading && paragraph
}

func extractGeneric(p page) (Document, error) {
	// Проверка адреса и доступа уже учла в том числе узлы внутри рекомендаций.
	prune(p.root, func(n *html.Node) bool {
		return n.Data == "footer" || class(n, "related-articles") || class(n, "related-posts") ||
			class(n, "jp-relatedposts") || n.Data == "article" && !hasText(n)
	})
	var roots []*html.Node
	for n := range p.root.Descendants() {
		if n.Type == html.ElementNode && n.Data == "article" {
			if firstTag(n, "article") != nil {
				return Document{}, ErrNoContent // Не смешиваем заголовок родителя с текстом потомка.
			}
			roots = append(roots, n)
		}
	}
	if len(roots) == 0 {
		main := uniqueElement(p.root, func(n *html.Node) bool { return n.Data == "main" })
		if main == nil {
			return Document{}, ErrNoContent
		}
		roots = append(roots, main)
	}
	if slices.ContainsFunc(roots, substackPostRoot) {
		if err := verifySubstackAccess(p); err != nil {
			return Document{}, err
		}
	}
	path := strings.TrimPrefix(p.addr.URL, "https://"+p.addr.Adapter)
	marked := strings.EqualFold(meta(p.root, "og:type"), "article")
	var root, title, body *html.Node
	for _, candidate := range roots {
		var h *html.Node
		substack := substackPostRoot(candidate)
		if substack {
			h = substackTitle(candidate)
			if h == nil {
				return Document{}, ErrAmbiguousTitle
			}
		} else {
			h = genericTitle(candidate, path)
		}
		b := genericCandidateBody(candidate, h, marked, substack)
		if b == nil {
			continue
		}
		if root != nil {
			return Document{}, ErrAmbiguousArticle
		}
		root, title, body = candidate, h, b
	}
	// При нескольких article одних абзацев без явного блока текста недостаточно.
	if root == nil || len(roots) > 1 && body == root {
		return Document{}, ErrNoContent
	}
	if p.substackProfile && !substackPostRoot(root) {
		return Document{}, ErrNoContent
	}
	return Document{Meta: blogMetadata(p, root, title), Body: body}, nil
}

func genericTitle(root *html.Node, path string) *html.Node {
	return uniqueElement(root, func(n *html.Node) bool {
		if n.Data != "h1" {
			return false
		}
		// Заголовок раздела бывает отдельной ссылкой перед заголовком публикации.
		link := firstTag(n, "a")
		href := attr(link, "href")
		section := strings.HasSuffix(href, "/") && strings.HasPrefix(path, href) && href != path
		return root.Data != "main" || !section || text(link) != text(n)
	})
}

func genericCandidateBody(root, title *html.Node, marked, substack bool) *html.Node {
	if title == nil || !hasText(title) {
		return nil
	}
	teaser := func(n *html.Node) bool { return class(n, "excerpt") || class(n, "teaser") }
	for n := root; n != nil; n = n.Parent {
		if teaser(n) {
			return nil
		}
	}
	if first(root, teaser) != nil {
		return nil
	}
	// Иногда post-content охватывает и шапку, и собственно блок текста.
	body := uniqueElement(root, func(n *html.Node) bool {
		if title.Parent.Data == "header" && title.Parent.Parent == n && class(n, "post-content") {
			return false
		}
		return genericBody(n) || substack && substackBody(n) ||
			marked && root.Data == "main" && class(n, "page-content") && class(n.Parent, "agora-body")
	})
	if body == nil {
		// Не заменяем несколько конкурирующих контейнеров всей статьёй.
		if substack || root.Data != "article" || first(root, genericBody) != nil || title.Parent != root {
			return nil
		}
		body = root
		root.RemoveChild(title)
	} else if containsNode(body, title) {
		return nil
	}
	if substack {
		if !marked || !substackBody(body) {
			return nil
		}
		prepareSubstackBody(body)
	}
	if !prepareBlogBody(body, body == root) {
		return nil
	}
	// Одни абзацы без разметки статьи неотличимы от длинного анонса.
	if !marked && !token(attr(body, "itemprop"), "articleBody") && first(body, genericBlock) == nil {
		return nil
	}
	return body
}

func genericBlock(n *html.Node) bool {
	switch n.Data {
	case "h2", "h3", "h4", "h5", "h6", "pre", "ul", "ol", "table", "blockquote":
		return hasText(n)
	}
	return false
}
