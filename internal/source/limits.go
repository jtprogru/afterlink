package source

import (
	"bytes"
	"context"
	"errors"
	"io"
	"unicode/utf8"

	"golang.org/x/net/html"
)

const (
	maxHTML  = 20 << 20
	maxNodes = 100_000
	maxDepth = 128
	maxValue = 64 << 10
)

var (
	ErrHTML      = errors.New("некорректный HTML, ожидается страница в UTF-8")
	ErrHTMLLimit = errors.New("превышен предел размера или сложности HTML")
)

func parsePage(ctx context.Context, raw []byte) (*html.Node, error) {
	if len(raw) > maxHTML {
		return nil, ErrHTMLLimit
	}
	if !utf8.Valid(raw) || bytes.IndexByte(raw, 0) >= 0 {
		return nil, ErrHTML
	}
	raw = bytes.TrimSpace(bytes.TrimPrefix(raw, []byte("\xef\xbb\xbf")))
	if len(raw) == 0 || raw[0] != '<' {
		return nil, ErrHTML
	}
	if err := checkTokens(ctx, raw); err != nil {
		return nil, err
	}
	root, err := html.Parse(bytes.NewReader(raw))
	if err != nil {
		return nil, ErrHTML
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// The HTML parser can insert elements and reconstruct formatting nodes.
	nodes, size := 0, 0
	var check func(*html.Node, int) error
	check = func(n *html.Node, depth int) error {
		nodes++
		size += len(n.Data)
		for _, a := range n.Attr {
			size += len(a.Key) + len(a.Val)
		}
		if depth > maxDepth || nodes > maxNodes || size > maxHTML {
			return ErrHTMLLimit
		}
		for child := range n.ChildNodes() {
			if err := check(child, depth+1); err != nil {
				return err
			}
		}
		return nil
	}
	if err := check(root, 0); err != nil {
		return nil, err
	}
	return root, nil
}

func checkTokens(ctx context.Context, raw []byte) error {
	z := html.NewTokenizer(bytes.NewReader(raw))
	z.SetMaxBuf(1 << 20)
	var stack []string
	for count := 0; count <= maxNodes; count++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		switch z.Next() {
		case html.ErrorToken:
			if z.Err() == io.EOF {
				return nil
			}
			return ErrHTMLLimit
		case html.EndTagToken:
			name, _ := z.TagName()
			for i := len(stack) - 1; i >= 0; i-- {
				if stack[i] == string(name) {
					stack = stack[:i]
					break
				}
			}
		case html.StartTagToken, html.SelfClosingTagToken:
			name, more := z.TagName()
			if len(name) > 256 {
				return ErrHTMLLimit
			}
			for i := 0; more; i++ {
				var k, v []byte
				k, v, more = z.TagAttr()
				if i >= 128 || len(k) > 256 || len(v) > maxValue {
					return ErrHTMLLimit
				}
			}
			switch string(name) {
			case "area", "base", "br", "col", "embed", "hr", "img", "input", "link", "meta", "param", "source", "track", "wbr":
				continue
			}
			if len(stack) >= maxDepth {
				return ErrHTMLLimit
			}
			stack = append(stack, string(name))
		}
	}
	return ErrHTMLLimit
}
