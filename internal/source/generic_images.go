package source

import (
	"net/url"
	"strconv"
	"strings"

	"golang.org/x/net/html"
)

// Сохраняем один набор вариантов до удаления source. Если есть обычный img,
// предпочитаем его: мы не знаем размер окна и не вычисляем медиавыражения.
func pictureFallback(picture *html.Node) {
	var set string
	for n := range picture.ChildNodes() {
		if n.Type != html.ElementNode {
			continue
		}
		switch n.Data {
		case "source":
			if set != "" || hasAttr(n, "media") {
				continue
			}
			switch strings.ToLower(attr(n, "type")) {
			case "", "image/png", "image/jpeg", "image/gif", "image/webp":
				set = attr(n, "srcset")
			}
		case "img":
			if set != "" && !hasAttr(n, "srcset") {
				n.Attr = append(n.Attr, html.Attribute{Key: "srcset", Val: set})
			}
			return
		}
	}
}

func genericImage(base *url.URL, img *html.Node) string {
	for _, key := range []string{"data-src", "data-lazy-src", "data-original", "data-srcset", "src", "srcset"} {
		raw := strings.TrimSpace(attr(img, key))
		if raw == "" {
			continue
		}
		var src string
		if strings.HasSuffix(key, "srcset") {
			src = largestImage(base, raw)
		} else {
			src = imageCandidate(base, raw)
		}
		if src != "" {
			return src
		}
	}
	return ""
}

func imageCandidate(base *url.URL, raw string) string {
	src := safeURL(base, raw, true)
	u, err := url.Parse(src)
	if err != nil || !PublicTarget(u, false) {
		return ""
	}
	return src
}

// В srcset запятая внутри URL (в том числе data:) не отделяет новый адрес.
func largestImage(base *url.URL, set string) string {
	const space = " \t\r\n\f"
	var best string
	var largest float64
	for set != "" {
		set = strings.TrimLeft(set, space+",")
		i := strings.IndexAny(set, space)
		if i < 0 {
			i = len(set)
		}
		raw := set[:i]
		set = set[i:]
		size := 1.0
		if strings.HasSuffix(raw, ",") {
			raw = strings.TrimRight(raw, ",")
		} else {
			var desc string
			desc, set, _ = strings.Cut(set, ",")
			if desc = strings.TrimSpace(desc); desc != "" {
				if !strings.HasSuffix(desc, "w") && !strings.HasSuffix(desc, "x") {
					continue
				}
				var err error
				size, err = strconv.ParseFloat(desc[:len(desc)-1], 64)
				if err != nil {
					continue
				}
			}
		}
		if size > largest {
			if src := imageCandidate(base, raw); src != "" {
				best, largest = src, size
			}
		}
	}
	return best
}
