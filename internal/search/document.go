package search

import (
	"context"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/jtprogru/afterlink/internal/archive"
	"github.com/jtprogru/afterlink/internal/article"
	"github.com/jtprogru/afterlink/internal/store"
)

type block struct {
	kind, section string
	start, end    int // half-open rune offsets in the original file, including its header
	raw, text     string
}

var (
	heading = regexp.MustCompile(`^#{1,6} `)
	item    = regexp.MustCompile(`^(?:- |[0-9]{1,10}\. )`)
	fence   = regexp.MustCompile("^(`{3,})[a-zA-Z0-9_+.#-]*$")
)

func markdown(ctx context.Context, s *store.Store, d store.SearchDocument) (string, error) {
	if d.MD.Kind != "md" || d.MD.ArticleID != d.ID {
		return "", ErrFile
	}
	data, err := archive.ReadVerified(ctx, s.Dir, d.MD)
	if err != nil {
		return "", ErrFile
	}
	return string(data), nil
}

// Only the first boundary, preceded by the generator's own fields, ends the header.
func extract(ctx context.Context, md string) ([]block, error) {
	header, body, ok := strings.Cut(md, article.HeaderBoundary)
	if !ok || !strings.HasPrefix(header, "# ") || !strings.Contains(header, "\n\n[Оригинал](") || !strings.Contains(header, ")\n\nСложность: ") {
		return nil, ErrFile
	}
	offset := utf8.RuneCountInString(md[:len(md)-len(body)])
	var blocks []block
	var section, closing string
	for len(body) > 0 {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		line, rest, _ := strings.Cut(body, "\n")
		raw := line
		plain := strings.TrimLeft(line, " >")
		kind := "paragraph"
		if list := item.FindString(plain); list != "" {
			kind = "list"
			plain = plain[len(list):]
		}
		switch {
		case plain == "" || plain == "---":
		case fence.MatchString(plain):
			closing = fence.FindStringSubmatch(plain)[1]
			kind = "code"
			for len(rest) > 0 {
				var next string
				next, rest, _ = strings.Cut(rest, "\n")
				if strings.TrimLeft(next, " >") == closing {
					closing = ""
					break
				}
			}
			if closing != "" {
				return nil, ErrFile
			}
			raw = strings.TrimSuffix(body[:len(body)-len(rest)], "\n")
		case heading.MatchString(plain):
			kind = "heading"
		default:
			// An odd trailing run ends in <br>; literal backslashes are doubled.
			for (len(line)-len(strings.TrimRight(line, `\`)))%2 == 1 && rest != "" {
				line, rest, _ = strings.Cut(rest, "\n")
				raw = strings.TrimSuffix(body[:len(body)-len(rest)], "\n")
			}
		}
		end := offset + utf8.RuneCountInString(raw)
		if plain != "" && plain != "---" {
			b := block{kind: kind, raw: raw, start: offset, end: end}
			b.text, _ = b.project(0, 0)
			if strings.TrimSpace(b.text) != "" {
				if kind == "heading" {
					section = clip(b.text, 256)
				}
				b.section = section
				blocks = append(blocks, b)
				if len(blocks) > 200000 {
					return nil, ErrFile
				}
			}
		}
		offset = end + 1
		body = rest
	}
	if len(blocks) == 0 {
		return nil, ErrFile
	}
	return blocks, nil
}

func clip(s string, n int) string {
	for i := range s {
		if n == 0 {
			return s[:i] + "…"
		}
		n--
	}
	return s
}

// project strips only syntax emitted by article.MarkdownDocument. For a selected
// window, also map each visible rune to its range in the verified file.
func (b block) project(from, to int) (string, []span) {
	s := b.raw
	var out strings.Builder
	var positions []span
	if b.kind == "code" {
		start := strings.IndexByte(s, '\n') + 1
		end := strings.LastIndexByte(s, '\n')
		if end < start {
			return "", nil
		}
		if to > 0 {
			offset := b.start + utf8.RuneCountInString(s[:start])
			for i := from; i < to; i++ {
				positions = append(positions, span{offset + i, offset + i + 1})
			}
		}
		return s[start:end], positions
	}
	s = strings.TrimLeft(s, " >")
	s = strings.TrimPrefix(s, item.FindString(s))
	s = strings.TrimPrefix(s, heading.FindString(s))
	pos := b.start + utf8.RuneCountInString(b.raw[:len(b.raw)-len(s)])
	ticks, visible, literalTicks := 0, 0, 0
	for len(s) > 0 {
		r, size := utf8.DecodeRuneInString(s)
		consumed := size
		skip := false
		switch {
		case literalTicks > 0:
			literalTicks--
		case r == '`':
			n := len(s) - len(strings.TrimLeft(s, "`"))
			if ticks == 0 || ticks == n {
				if ticks == 0 {
					ticks = n
				} else {
					ticks = 0
				}
				consumed = n
				skip = true
			} else {
				literalTicks = n - 1
			}
		case ticks != 0:
		case r == '\\' && len(s) > 1:
			r, size = utf8.DecodeRuneInString(s[1:])
			consumed = size + 1
		case r == ']' && strings.HasPrefix(s, "]("):
			if i := strings.IndexByte(s, ')'); i >= 0 {
				consumed = i + 1
				skip = true
			}
		case r == '*' || r == '~' || r == '[' || strings.HasPrefix(s, "!["):
			skip = true
		case strings.HasPrefix(s, "&lt;"):
			r = '<'
			consumed = 4
		case strings.HasPrefix(s, "&gt;"):
			r = '>'
			consumed = 4
		case strings.HasPrefix(s, "&amp;"):
			r = '&'
			consumed = 5
		}
		next := pos + utf8.RuneCountInString(s[:consumed])
		if !skip {
			if to == 0 {
				out.WriteRune(r)
			} else if visible >= from {
				positions = append(positions, span{pos, next})
			}
			visible++
			if visible == to {
				break
			}
		}
		pos = next
		s = s[consumed:]
	}
	return out.String(), positions
}
