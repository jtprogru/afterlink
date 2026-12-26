package feeds

import (
	"bytes"
	"io"
	"net/url"
	"slices"
	"strings"

	"github.com/jtprogru/afterlink/internal/httpclient"
	"golang.org/x/net/html"
)

// IsBlogMask отличает обозначение раздела от параметров персональной ленты.
func IsBlogMask(raw string) bool {
	return !strings.Contains(raw, "?") && strings.HasSuffix(strings.TrimSpace(raw), "/*")
}

// DiscoverLinks предлагает адреса, объявленные на странице. Не загружает ленты и не исполняет скрипты.
func DiscoverLinks(page *url.URL, body []byte) []string {
	z := html.NewTokenizer(bytes.NewReader(body))
	var links []string
	for {
		switch z.Next() {
		case html.ErrorToken:
			if z.Err() != io.EOF {
				return nil
			}
			return links
		case html.StartTagToken, html.SelfClosingTagToken:
			tag := z.Token()
			if tag.Data != "link" && tag.Data != "a" && tag.Data != "base" {
				continue
			}
			var href string
			var alternate, xmlType, label bool
			for _, a := range tag.Attr {
				switch a.Key {
				case "href":
					href = strings.TrimSpace(a.Val)
				case "rel":
					alternate = slices.Contains(strings.Fields(strings.ToLower(a.Val)), "alternate")
				case "type":
					kind, _, _ := strings.Cut(a.Val, ";")
					xmlType = strings.EqualFold(kind, "application/rss+xml") || strings.EqualFold(kind, "application/atom+xml")
				case "title", "aria-label":
					label = label || strings.EqualFold(a.Val, "RSS") || strings.EqualFold(a.Val, "Atom")
				}
			}
			if tag.Data == "base" {
				// Не подставляем адрес страницы вместо указанной издателем другой базы ссылок.
				if href != "" && href != page.String() {
					return nil
				}
				continue
			}
			isFeed := alternate && xmlType
			if tag.Data == "a" {
				isFeed = label || xmlType || strings.HasSuffix(href, ".rss") || strings.HasSuffix(href, ".atom")
			}
			if !isFeed || href == "" || len(href) > 8192 || strings.ContainsAny(href, "?#") {
				continue
			}
			resolved, err := page.Parse(href)
			if err != nil {
				continue
			}
			u, err := httpclient.ValidateBlogURL(resolved.String())
			if err != nil || u.Host != page.Host || u.Path == page.Path {
				continue
			}
			if raw := u.String(); !slices.Contains(links, raw) && len(links) < 8 {
				links = append(links, raw)
			}
		}
	}
}
