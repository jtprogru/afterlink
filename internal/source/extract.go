package source

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

var (
	ErrUnverifiedID     = errors.New("не удалось подтвердить адрес или ID статьи в HTML")
	ErrMismatchedID     = errors.New("адрес или ID статьи не совпадает с HTML")
	ErrNoContent        = errors.New("не найден заголовок или текст статьи")
	ErrAmbiguousTitle   = errors.New("не удалось однозначно определить заголовок статьи")
	ErrAmbiguousArticle = fmt.Errorf("%w: не удалось однозначно определить основной текст статьи", ErrNoContent)
	ErrEmptyBody        = errors.New("пустой текст статьи")
)

type page struct {
	root            *html.Node
	addr            Address
	jsonLD          []string
	substackProfile bool
}

func (a Address) matches(raw string) bool {
	u, err := articleURL(raw)
	if err != nil {
		return false
	}
	base, _ := url.Parse(a.URL)
	if a.IsGeneric() && ambiguousPath(u) {
		return false
	}
	other, err := Resolve(base.ResolveReference(u).String())
	return err == nil && a.SameArticle(other)
}

func (p *page) verify(site adapter) error {
	var witnesses []*html.Node
	var canonical *html.Node
	canonicalCount := 0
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
			canonicalCount++
			href := attr(n, "href")
			if site.domain == "" && href == "" {
				continue
			}
			canonical = n
			if !p.addr.matches(href) {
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
		if site.domain == "" && n.Data == "picture" {
			pictureFallback(n)
		}
		if site.domain == "" && n.Data == "aside" && genericAside(n) {
			// Markdown исключает боковые панели; редакционная врезка — часть текста.
			n.Data, n.DataAtom = "section", atom.Section
		}
		return unwanted(n)
	})
	if site.domain == "" {
		if canonicalCount != 1 || !containsNode(p.root, canonical) || canonical.Parent.Data != "head" {
			return ErrUnverifiedID
		}
	} else if !slices.ContainsFunc(witnesses, func(n *html.Node) bool { return containsNode(p.root, n) }) {
		return ErrUnverifiedID
	}
	if paywall {
		return ErrPaywall
	}
	return nil
}

// Extract uses the same identity and content checks for downloads, uploads and local reads.
func Extract(ctx context.Context, addr Address, raw []byte) (*Document, error) {
	return ExtractPage(ctx, addr, "", raw)
}

// ExtractPage дополнительно сверяет адрес страницы с последним переходом при загрузке.
func ExtractPage(ctx context.Context, addr Address, redirectURL string, raw []byte) (*Document, error) {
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
	if addr.IsGeneric() {
		site = adapter{paywall: genericPaywall, extract: extractGeneric}
	} else if site.extract == nil {
		return nil, ErrUnsupported
	}
	p := page{root: root, addr: addr}
	if profile := substackProfile.FindStringSubmatch(addr.URL); profile != nil {
		p.addr, err = substackDestination(root, addr, profile[2])
		if err != nil {
			return nil, err
		}
		p.substackProfile = p.addr != addr
	}
	if redirectURL != "" && addr.IsGeneric() && redirectURL != p.addr.URL {
		return nil, ErrMismatchedID
	}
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
	base, _ := url.Parse(p.addr.URL)
	if err := cleanBody(base, d.Body, addr.IsGeneric()); err != nil {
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
