package source

import (
	"context"
	"errors"
	"net/url"
	"slices"
	"strings"

	"golang.org/x/net/html"
)

var (
	ErrUnverifiedID = errors.New("ID статьи не подтверждён в HTML")
	ErrMismatchedID = errors.New("адрес или ID статьи не совпадает с HTML")
	ErrNoContent    = errors.New("не найден заголовок или текст статьи")
	ErrEmptyBody    = errors.New("пустой текст статьи")
)

type page struct {
	root   *html.Node
	addr   Address
	jsonLD []string
}

func (a Address) matches(raw string) bool {
	u, err := articleURL(raw)
	if err != nil {
		return false
	}
	base, _ := url.Parse(a.URL)
	other, err := Resolve(base.ResolveReference(u).String())
	return err == nil && a.Adapter == other.Adapter && a.ExternalKey == other.ExternalKey
}

func (p *page) verify(site adapter) error {
	var witnesses []*html.Node
	paywall := false
	for n := range p.root.Descendants() {
		if n.Type != html.ElementNode {
			continue
		}
		if site.paywall != nil && site.paywall(n) {
			paywall = true
		}
		switch {
		case n.Data == "link" && token(attr(n, "rel"), "canonical"):
			if !p.addr.matches(attr(n, "href")) {
				return ErrMismatchedID
			}
		case n.Data == "meta" && (strings.EqualFold(attr(n, "property"), "og:url") || strings.EqualFold(attr(n, "name"), "og:url")):
			if !p.addr.matches(attr(n, "content")) {
				return ErrMismatchedID
			}
		case n.Data == "article" && site.idAttr != "" && hasAttr(n, site.idAttr):
			if attr(n, site.idAttr) != p.addr.ExternalKey {
				return ErrMismatchedID
			}
		default:
			continue
		}
		witnesses = append(witnesses, n)
	}
	// Even hidden witnesses must agree, but a hidden template alone cannot prove identity.
	prune(p.root, func(n *html.Node) bool {
		if n.Data == "script" && strings.EqualFold(attr(n, "type"), "application/ld+json") && n.FirstChild != nil {
			p.jsonLD = append(p.jsonLD, n.FirstChild.Data)
		}
		return unwanted(n)
	})
	if !slices.ContainsFunc(witnesses, func(n *html.Node) bool { return containsNode(p.root, n) }) {
		return ErrUnverifiedID
	}
	if paywall {
		return ErrPaywall
	}
	return nil
}

// Extract uses the same identity and content checks for downloads, uploads and local reads.
func Extract(ctx context.Context, addr Address, raw []byte) (*Document, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	checked, err := Resolve(addr.URL)
	if err != nil || checked != addr {
		return nil, errURL
	}
	root, err := parsePage(ctx, raw)
	if err != nil {
		return nil, err
	}
	site := byDomain(addr.Adapter)
	p := page{root: root, addr: addr}
	if err := p.verify(site); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	d, err := site.extract(p)
	if err != nil {
		return nil, err
	}
	if d.Body == nil || d.Meta.Title == "" {
		return nil, ErrNoContent
	}
	if d.Body.Parent != nil {
		d.Body.Parent.RemoveChild(d.Body)
	}
	base, _ := url.Parse(addr.URL)
	if err := cleanBody(base, d.Body); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(d.Meta.Title) > maxValue || len(d.Meta.Author) > maxValue || len(d.Meta.Complexity) > maxValue {
		return nil, ErrHTMLLimit
	}
	if !hasText(d.Body) {
		return nil, ErrEmptyBody
	}
	return &d, nil
}
