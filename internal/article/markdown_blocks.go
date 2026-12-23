package article

import (
	"strconv"
	"strings"

	"golang.org/x/net/html"
)

func (m *markdown) indent(s, first, rest string) {
	for line := range strings.SplitSeq(s, "\n") {
		if m.err != nil {
			return
		}
		if line == "" {
			m.write(m.sep)
			m.write(strings.TrimRight(first, " "))
		} else {
			m.put(first)
			m.write(line)
		}
		first = rest
		m.sep = "\n"
	}
}

func (m *markdown) list(n *html.Node) {
	if !m.flat && n.Parent != nil && n.Parent.Data == "li" {
		m.sep = "\n"
	} else {
		m.block()
	}
	number, err := strconv.Atoi(markdownAttr(n, "start"))
	if err != nil || number < 0 || number > 999_999_999 {
		number = 1
	}
	for item := range n.ChildNodes() {
		if item.Type != html.ElementNode || item.Data != "li" || markdownSkip(item) {
			continue
		}
		marker := "- "
		if n.Data == "ol" {
			marker = strconv.Itoa(number) + ". "
			number++
		}
		part := m.fragment(item, m.flat)
		if m.err != nil {
			return
		}
		if part.out.Len() == 0 {
			continue
		}
		if m.flat {
			m.put(part.out.String())
			m.space()
		} else {
			m.indent(part.out.String(), marker, strings.Repeat(" ", len(marker)))
		}
	}
	m.block()
}

func markdownLanguage(n *html.Node) string {
	for class := range strings.FieldsSeq(markdownAttr(n, "class")) {
		lang, ok := strings.CutPrefix(class, "language-")
		if !ok {
			lang, ok = strings.CutPrefix(class, "lang-")
		}
		if ok && len(lang) <= 64 && strings.Trim(lang, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_+.#-") == "" {
			return lang
		}
	}
	return ""
}

func (m *markdown) code(n *html.Node) {
	block := n.Data == "pre" && !m.flat
	language := markdownLanguage(n)
	raw := &markdown{markdownBudget: m.markdownBudget}
	var collect func(*html.Node)
	collect = func(c *html.Node) {
		if markdownSkip(c) || m.err != nil {
			return
		}
		if c.Type == html.TextNode {
			raw.write(c.Data)
			return
		}
		if c.Type == html.ElementNode && c.Data == "br" {
			raw.write("\n")
		}
		if c.Type == html.ElementNode && c.Data == "code" && language == "" {
			language = markdownLanguage(c)
		}
		for child := range c.ChildNodes() {
			collect(child)
		}
	}
	collect(n)
	s := strings.ReplaceAll(raw.out.String(), "\r", "\n")
	if s == "" {
		return
	}
	m.visible = m.visible || strings.TrimSpace(s) != ""
	longest, run := 0, 0
	for i := 0; i < len(s); i++ {
		if s[i] == '`' {
			run++
			longest = max(longest, run)
		} else {
			run = 0
		}
	}
	if block {
		fence := strings.Repeat("`", max(3, longest+1))
		m.block()
		m.put(fence)
		m.write(language)
		m.write("\n")
		m.write(s)
		if !strings.HasSuffix(s, "\n") {
			m.write("\n")
		}
		m.write(fence)
		m.block()
		return
	}
	s = strings.ReplaceAll(s, "\n", " ")
	if m.cell {
		s = strings.ReplaceAll(s, "|", `\|`)
	}
	// Adjacent backtick runs otherwise merge into one delimiter.
	if strings.HasSuffix(m.out.String(), "`") {
		m.space()
	}
	fence := strings.Repeat("`", longest+1)
	pad := strings.HasPrefix(s, "`") || strings.HasSuffix(s, "`") || strings.HasPrefix(s, " ") && strings.HasSuffix(s, " ") && strings.TrimSpace(s) != ""
	m.put(fence)
	if pad {
		m.write(" ")
	}
	m.write(s)
	if pad {
		m.write(" ")
	}
	m.write(fence)
}

type markdownCell struct {
	node   *html.Node
	column int
}

type markdownRow struct {
	group *html.Node
	cells []markdownCell
}

func markdownSpan(cell *html.Node, key string) int {
	s := strings.TrimPrefix(strings.TrimSpace(markdownAttr(cell, key)), "+")
	if s == "" || s[0] < '0' || s[0] > '9' {
		return 1
	}
	// Parse the HTML numeric prefix, stopping at the larger of the two span limits.
	n := 0
	for i := 0; i < len(s) && s[i] >= '0' && s[i] <= '9' && n < 65534; i++ {
		n = n*10 + int(s[i]-'0')
	}
	if key == "colspan" {
		return min(max(1, n), 1000)
	}
	return min(n, 65534)
}

// Record only the top-left cell of each span; GFM needs empty continuation
// slots, not a second copy of the label or a dense grid of node pointers.
func (m *markdown) layoutTable(rows []markdownRow) int {
	// Each column requires at least "  |" per row and " --- |" in the delimiter.
	maxWidth := (maxMarkdown - m.out.Len()) / (3*len(rows) + 6)
	var occupiedUntil []int
	width := 0
	for i, row := range rows {
		if m.err = m.ctx.Err(); m.err != nil {
			return 0
		}
		if i > 0 && rows[i-1].group != row.group {
			clear(occupiedUntil)
		}
		col := 0
		for j, cell := range row.cells {
			span := markdownSpan(cell.node, "colspan")
			for k := col; k < col+span && k < len(occupiedUntil); k++ {
				if occupiedUntil[k] > i {
					col = k + 1
				}
			}
			end := col + span
			if end > maxWidth {
				m.err = errMarkdownLimit
				return 0
			}
			row.cells[j].column = col
			height := markdownSpan(cell.node, "rowspan")
			if height == 0 { // Until the next row group clears occupiedUntil.
				height = len(rows) - i
			}
			if height > 1 && i+1 < len(rows) && rows[i+1].group == row.group {
				if end > len(occupiedUntil) {
					occupiedUntil = append(occupiedUntil, make([]int, end-len(occupiedUntil))...)
				}
				for k := col; k < end; k++ {
					occupiedUntil[k] = i + height
				}
			}
			col = end
		}
		width = max(width, col)
	}
	return width
}

func (m *markdown) table(n *html.Node) {
	m.block()
	var rows []markdownRow
	var collect func(*html.Node)
	collect = func(parent *html.Node) {
		for child := range parent.ChildNodes() {
			if child.Type != html.ElementNode || markdownSkip(child) {
				continue
			}
			switch child.Data {
			case "thead", "tbody", "tfoot":
				collect(child)
			case "caption":
				m.children(child)
				m.block()
			case "tr":
				row := markdownRow{group: parent}
				for cell := range child.ChildNodes() {
					if cell.Type == html.ElementNode && (cell.Data == "th" || cell.Data == "td") && !markdownSkip(cell) {
						row.cells = append(row.cells, markdownCell{node: cell})
					}
				}
				if len(row.cells) > 0 || len(rows) > 0 {
					rows = append(rows, row)
				}
			}
		}
	}
	collect(n)
	if len(rows) == 0 || m.err != nil {
		return
	}
	if m.flat {
		for _, row := range rows {
			for _, cell := range row.cells {
				m.children(cell.node)
				m.space()
			}
		}
		return
	}
	// Pad ragged rows: GFM silently discards cells beyond the header width.
	if rows[0].cells[0].node.Data != "th" {
		rows = append([]markdownRow{{}}, rows...)
	}
	width := m.layoutTable(rows)
	if m.err != nil {
		return
	}
	for i, row := range rows {
		m.put("|")
		next := 0
		for col := 0; col < width; col++ {
			if m.err != nil {
				return
			}
			m.write(" ")
			if next < len(row.cells) && row.cells[next].column == col {
				m.write(m.fragment(row.cells[next].node, true).out.String())
				next++
			}
			m.write(" |")
		}
		if i == 0 {
			m.write("\n|")
			m.write(strings.Repeat(" --- |", width))
		}
		m.sep = "\n"
	}
	m.block()
}
