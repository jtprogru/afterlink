package article

import (
	"context"
	"errors"
	"net/url"
	"os"
	"strings"
	"unicode/utf8"

	"golang.org/x/net/html"
)

// HeaderBoundary ends the generated header. Only its first occurrence is structural.
const HeaderBoundary = "\n\n---\n\n"

const maxMarkdown = 32 << 20

var errMarkdownLimit = errors.New("article exceeds Markdown conversion limits")

// Markdown converts a sanitized article subtree. Extraction resolves relative
// URLs except same-page fragments, which need MarkdownDocument's original URL.
func Markdown(ctx context.Context, body *html.Node) ([]byte, error) {
	m := newMarkdown(ctx)
	m.article(body)
	return m.result()
}

// ComplexityLabel is a display hint, never a source fact or a filter value.
func ComplexityLabel(actual string) string {
	if value := strings.TrimSpace(actual); value != "" {
		return value
	}
	if hint := strings.TrimSpace(os.Getenv("AFTERLINK_DEFAULT_COMPLEXITY")); hint != "" {
		return hint + " (по умолчанию)"
	}
	return "Не указана"
}

// MarkdownDocument adds the single metadata header used by downloads and search.
func MarkdownDocument(ctx context.Context, body *html.Node, title, originalURL, complexity string, labels []string) ([]byte, error) {
	m := newMarkdown(ctx)
	dest := markdownURL(originalURL, false)
	if dest == "" || strings.TrimSpace(title) == "" {
		return nil, errors.New("invalid article title or URL")
	}
	m.baseURL, _, _ = strings.Cut(originalURL, "#")
	m.write("# ")
	m.text(strings.TrimSpace(title))
	m.write("\n\n[Оригинал](" + dest + ")\n\nСложность: ")
	m.text(ComplexityLabel(complexity))
	if len(labels) > 0 {
		m.write("\n\nМетки: ")
		for i, label := range labels {
			if i != 0 {
				m.write(", ")
			}
			m.text(strings.TrimSpace(label))
		}
	}
	m.write(strings.TrimSuffix(HeaderBoundary, "\n\n"))
	m.block() // the first body token flushes the rest of HeaderBoundary
	m.article(body)
	return m.result()
}

type markdownBudget struct {
	ctx          context.Context
	baseURL      string
	err          error
	nodes, bytes int
	visible      bool
}

type markdown struct {
	*markdownBudget
	out     strings.Builder
	sep     string
	flat    bool // collapse blocks in headings, link labels and table cells
	leading bool // preserve a leading space outside inline delimiters
	cell    bool // GFM splits on pipes even inside code spans
}

func newMarkdown(ctx context.Context) *markdown {
	// Charge intermediate fragments too, to bound repeated indentation of nested blocks.
	return &markdown{markdownBudget: &markdownBudget{ctx: ctx, nodes: 200_000, bytes: 4 * maxMarkdown}}
}

func (m *markdown) article(n *html.Node) {
	if m.err != nil {
		return
	}
	if n == nil {
		m.err = errors.New("missing article body")
		return
	}
	m.check(n, 0)
	m.node(n)
	if m.err == nil && !m.visible {
		m.err = errors.New("empty article body")
	}
}

func (m *markdown) check(n *html.Node, depth int) {
	m.nodes--
	m.bytes -= len(n.Data)
	if depth > 256 || m.nodes < 0 || m.bytes < 0 {
		m.err = errMarkdownLimit
		return
	}
	if !utf8.ValidString(n.Data) {
		m.err = errors.New("invalid UTF-8 in article")
		return
	}
	for _, a := range n.Attr {
		m.bytes -= len(a.Val)
		if m.bytes < 0 {
			m.err = errMarkdownLimit
			return
		}
		if !utf8.ValidString(a.Val) {
			m.err = errors.New("invalid UTF-8 in article attribute")
			return
		}
	}
	if m.err = m.ctx.Err(); m.err != nil {
		return
	}
	for c := range n.ChildNodes() {
		m.check(c, depth+1)
		if m.err != nil {
			return
		}
	}
}

func (m *markdown) result() ([]byte, error) {
	m.write("\n")
	if m.err != nil {
		return nil, m.err
	}
	if err := m.ctx.Err(); err != nil {
		return nil, err
	}
	return []byte(m.out.String()), nil
}

func (m *markdown) write(s string) {
	if m.err != nil {
		return
	}
	if len(s) > maxMarkdown-m.out.Len() || len(s) > m.bytes {
		m.err = errMarkdownLimit
		return
	}
	m.bytes -= len(s)
	m.out.WriteString(s)
}

// Defer separators so empty elements and source indentation do not add blank lines.
func (m *markdown) put(s string) {
	if s == "" {
		return
	}
	if m.out.Len() > 0 {
		m.write(m.sep)
	}
	m.sep = ""
	m.write(s)
}

func (m *markdown) space() {
	if m.out.Len() == 0 {
		m.leading = true
	}
	if m.sep == "" {
		m.sep = " "
	}
}

func (m *markdown) block() {
	if m.flat {
		m.space()
	} else {
		m.sep = "\n\n"
	}
}

func (m *markdown) text(s string) {
	if !utf8.ValidString(s) {
		m.err = errors.New("invalid UTF-8 in Markdown")
		return
	}
	if trimmed := strings.TrimLeft(s, " \t\n\r\f"); len(trimmed) < len(s) {
		m.space()
		s = trimmed
	}
	if len(s) > 1<<20 {
		m.out.Grow(min(len(s)+1, maxMarkdown-m.out.Len()))
	}
	start := 0
	for i := 0; i < len(s); i++ {
		if i%16384 == 0 {
			if m.err != nil {
				return
			}
			if m.err = m.ctx.Err(); m.err != nil {
				return
			}
		}
		var repl string
		switch s[i] {
		case ' ', '\t', '\r', '\n', '\f':
			m.put(s[start:i])
			m.space()
			start = i + 1
			continue
		case '&':
			repl = "&amp;"
		case '<':
			repl = "&lt;"
		case '>':
			repl = "&gt;"
		case '\\', '`', '*', '_', '~', '[', ']', '|', '#':
			repl = "\\" + s[i:i+1]
		case '!':
			if i+1 == len(s) {
				repl = "\\!"
			}
		case '-', '+', '=':
			if i == 0 {
				repl = "\\" + s[i:i+1]
			}
		case '.', ')':
			if i > 0 && i <= 9 && (i+1 == len(s) || strings.ContainsRune(" \t\n\r\f", rune(s[i+1]))) && strings.Trim(s[:i], "0123456789") == "" {
				repl = "\\" + s[i:i+1]
			}
		}
		if repl != "" {
			m.put(s[start:i])
			m.put(repl)
			start = i + 1
		}
	}
	m.put(s[start:])
}

func markdownAttr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key && a.Namespace == "" {
			return a.Val
		}
	}
	return ""
}

func markdownSkip(n *html.Node) bool {
	if n.Type != html.ElementNode {
		return false
	}
	if n.Namespace != "" {
		return true
	}
	switch n.Data {
	case "head", "script", "style", "svg", "math", "object", "iframe", "template", "noscript", "nav", "aside", "form", "button", "footer":
		return true
	}
	for _, a := range n.Attr {
		if a.Key == "hidden" || a.Key == "aria-hidden" && a.Val == "true" {
			return true
		}
	}
	return false
}

var markdownDestination = strings.NewReplacer("(", "%28", ")", "%29", "<", "%3C", ">", "%3E", "|", "%7C", "&", "&amp;", "`", "%60")

func markdownURL(s string, mail bool) string {
	if len(s) > 8192*utf8.UTFMax || !utf8.ValidString(s) || strings.ContainsAny(s, "\\ \t\r\n") {
		return ""
	}
	u, err := url.Parse(s)
	if err != nil {
		return ""
	}
	if (u.Scheme == "https" || u.Scheme == "http") && u.Hostname() != "" || mail && u.Scheme == "mailto" && u.Opaque != "" {
		return markdownDestination.Replace(s)
	}
	return ""
}

func (m *markdown) children(n *html.Node) {
	for c := range n.ChildNodes() {
		m.node(c)
		if m.err != nil {
			return
		}
	}
}

func (m *markdown) fragment(n *html.Node, flat bool) *markdown {
	part := &markdown{markdownBudget: m.markdownBudget, flat: flat, cell: m.cell || n.Data == "td" || n.Data == "th"}
	part.children(n)
	return part
}

func (m *markdown) node(n *html.Node) {
	if m.err != nil || markdownSkip(n) {
		return
	}
	if m.err = m.ctx.Err(); m.err != nil {
		return
	}
	switch n.Type {
	case html.TextNode:
		m.visible = m.visible || strings.TrimSpace(n.Data) != ""
		m.text(n.Data)
		return
	case html.DocumentNode:
		m.children(n)
		return
	case html.ElementNode:
	default:
		return
	}
	switch n.Data {
	case "br":
		if m.flat {
			m.space()
		} else {
			m.put("\\\n")
		}
	case "hr":
		m.block()
		m.put("---")
		m.block()
	case "h1", "h2", "h3", "h4", "h5", "h6":
		title := m.fragment(n, true).out.String()
		if title != "" {
			m.block()
			if !m.flat {
				m.put(strings.Repeat("#", max(2, int(n.Data[1]-'0'))) + " ")
			}
			m.put(title)
			m.block()
		}
	case "strong", "b", "i", "em", "del", "s", "strike", "a":
		open, close := "*", "*"
		switch n.Data {
		case "strong", "b":
			open, close = "**", "**"
		case "del", "s", "strike":
			open, close = "~~", "~~"
		case "a":
			href := markdownAttr(n, "href")
			if strings.HasPrefix(href, "#") {
				href = m.baseURL + href
			}
			dest := markdownURL(href, true)
			if dest == "" {
				m.children(n)
				return
			}
			open, close = "[", "]("+dest+")"
		}
		part := m.fragment(n, true)
		if part.leading {
			m.space()
		}
		if part.out.Len() != 0 {
			m.put(open)
			m.write(part.out.String())
			m.write(close)
		}
		if part.sep != "" {
			m.space()
		}
	case "img":
		alt := strings.TrimSpace(markdownAttr(n, "alt"))
		dest := markdownURL(markdownAttr(n, "src"), false)
		m.visible = m.visible || alt != "" || dest != ""
		if dest == "" {
			m.text(alt)
			return
		}
		m.put("![")
		m.text(alt)
		m.write("](" + dest + ")")
	case "code", "pre":
		m.code(n)
	case "ul", "ol":
		m.list(n)
	case "blockquote":
		m.block()
		part := m.fragment(n, m.flat)
		if part.out.Len() == 0 {
			return
		}
		if m.flat {
			m.put(part.out.String())
		} else {
			m.indent(part.out.String(), "> ", "> ")
		}
		m.block()
	case "table":
		m.table(n)
	case "p", "div", "section", "article", "main", "header", "figure", "figcaption", "details", "summary", "dl", "dt", "dd":
		m.block()
		m.children(n)
		m.block()
	default:
		m.children(n)
	}
}
