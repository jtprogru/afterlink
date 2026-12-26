package feeds

import (
	"encoding/xml"
	"errors"
	"io"
	"strings"

	"github.com/jtprogru/afterlink/internal/httpclient"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

// Автономная проба 03: одна карта, неизменная область, без сети, БД и фиктивной ленты.
// nil отличает отсутствие первой корректной карты от пустой начальной границы.
type sitemapProbe struct {
	scope store.FeedScope
	seen  map[string]bool
}

func (p *sitemapProbe) accept(data string) ([]string, error) {
	links, err := sitemapLinks(data)
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, raw := range links {
		u, err := httpclient.ValidateURL(raw)
		if err != nil {
			return nil, errXML
		}
		if !matches(p.scope, u) {
			continue
		}
		a, err := source.Resolve(u.String())
		switch {
		case err == nil:
			ids = append(ids, store.ArticleIdentity(a))
		case errors.Is(err, source.ErrUnsupported):
			ids = append(ids, "url:"+u.String())
		default:
			return nil, errXML
		}
	}
	first := p.seen == nil
	if first {
		p.seen = make(map[string]bool)
	}
	var fresh []string
	for _, id := range ids {
		if !first && !p.seen[id] {
			fresh = append(fresh, id)
		}
		p.seen[id] = true
	}
	return fresh, nil
}

// Принимаем только urlset/url/loc. Не читаем lastmod как дату публикации.
func sitemapLinks(data string) ([]string, error) {
	const ns = "http://www.sitemaps.org/schemas/sitemap/0.9"
	if len(data) > 5<<20 {
		return nil, errXML
	}
	dec := xml.NewDecoder(strings.NewReader(strings.TrimPrefix(data, "\ufeff")))
	var links []string
	var loc strings.Builder
	var reading, found bool
	depth, count := 0, 0
	for {
		pos := dec.InputOffset()
		token, err := dec.Token()
		if err == io.EOF && depth == 0 && count > 0 {
			return links, nil
		}
		if err != nil {
			return nil, errXML
		}
		switch el := token.(type) {
		case xml.Directive:
			return nil, errXML
		case xml.ProcInst:
			if pos != 0 || el.Target != "xml" || !declaration.Match(el.Inst) {
				return nil, errXML
			}
		case xml.StartElement:
			depth++
			count++
			if reading || depth > 64 || count > 100000 || len(el.Attr) > 64 {
				return nil, errXML
			}
			switch depth {
			case 1:
				if count != 1 || el.Name != (xml.Name{Space: ns, Local: "urlset"}) {
					return nil, errXML
				}
			case 2:
				if len(links) >= 1000 || el.Name != (xml.Name{Space: ns, Local: "url"}) {
					return nil, errXML
				}
				found = false
				loc.Reset()
			case 3:
				if el.Name == (xml.Name{Space: ns, Local: "loc"}) {
					if found {
						return nil, errXML
					}
					reading, found = true, true
				}
			}
		case xml.CharData:
			if reading {
				if loc.Len()+len(el) > 8192 {
					return nil, errXML
				}
				loc.Write(el)
			} else if depth < 3 && strings.TrimSpace(string(el)) != "" {
				return nil, errXML
			}
		case xml.EndElement:
			if depth == 3 {
				reading = false
			}
			if depth == 2 {
				if !found {
					return nil, errXML
				}
				links = append(links, strings.TrimSpace(loc.String()))
			}
			depth--
		}
	}
}
