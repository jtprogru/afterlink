package source

import (
	"net/url"
	"strings"
	"testing"
	"unicode/utf8"

	"golang.org/x/net/html"
)

func FuzzResolve(f *testing.F) {
	for _, raw := range []string{
		habrURL, mediumURL, xakepURL,
		"https://HABR.com/en/companies/acme/articles/00042?x=1#part",
		"https://alice.medium.com/@автор/Статья-A1B2C3D4E5F6",
		"https://xakep.ru/2024/02/29/Сеть/",
		"https://xakep.ru/2024/02/29/%D0\xb0/",
		"https://medium.com/%252e%252e/a1b2c3d4e5f6",
		habrURL + "?" + strings.Repeat("a", maxURL-len(habrURL)),
	} {
		f.Add(raw)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		if len(raw) > maxURL*utf8.UTFMax {
			t.Skip()
		}
		a, err := Resolve(raw)
		if err != nil {
			return
		}
		if !utf8.ValidString(raw) || utf8.RuneCountInString(raw) > maxURL || a.ExternalKey == "" {
			t.Fatal("accepted invalid article address")
		}
		u, err := url.Parse(a.URL)
		if err != nil || u.Scheme != "https" || u.User != nil || u.Host != u.Hostname() || u.Fragment != "" {
			t.Fatal("unsafe normalized URL")
		}
		if again, err := Resolve(a.URL); err != nil || again != a {
			t.Fatal("normalization changed article identity")
		}
		if id, err := ParseArticleID(string(a.ArticleID())); err != nil || id != a.ArticleID() {
			t.Fatal("invalid article ID")
		}
	})
}

func FuzzExtract(f *testing.F) {
	// Keep the identity witnesses intact for most mutations so they reach the adapter and cleaner.
	fixtures := []struct{ url, prefix, suffix string }{
		{habrURL, `<article data-article-id="42"><h1>Title</h1><div id="post-content-body">`, `</div></article>`},
		{xakepURL, `<link rel="canonical" href="` + xakepURL + `"><article class="entry"><h1>Title</h1><div class="entry-content">`, `</div></article>`},
		{mediumURL, `<meta property="og:url" content="` + mediumURL + `"><article><h1>Title</h1><section>`, `</section></article>`},
		{habrURL, "", ""},
	}
	f.Add(byte(0), `<p>Text<a href="#part">Link</a><script>noise</script></p>`)
	f.Add(byte(0), strings.Repeat("<div>", maxDepth+1)+"Text")
	f.Add(byte(1), `<figure class="entry__cover"><img src="/image.png"></figure>Text`)
	f.Add(byte(2), `<section>Text<img data-src="//miro.medium.com/image.png"></section>`)
	f.Add(byte(3), sample)
	f.Add(byte(3), "<article>\xff")
	f.Fuzz(func(t *testing.T, index byte, input string) {
		if len(input) > 64<<10 {
			t.Skip()
		}
		fixture := fixtures[int(index)%len(fixtures)]
		raw := []byte(fixture.prefix + input + fixture.suffix)
		d, err := Extract(t.Context(), address(t, fixture.url), raw)
		if err != nil {
			return
		}
		if !utf8.Valid(raw) || strings.TrimSpace(d.Meta.Title) == "" || d.Body == nil || d.Body.Parent != nil || text(d.Body) == "" {
			t.Fatal("invalid extracted document")
		}
		for n := range d.Body.Descendants() {
			if n.Type != html.ElementNode {
				continue
			}
			switch n.Data {
			case "script", "style", "form", "iframe", "template", "object", "svg", "math":
				t.Fatalf("unsafe element %q", n.Data)
			}
			for _, a := range n.Attr {
				if strings.HasPrefix(a.Key, "on") || a.Key == "style" || a.Key == "srcset" {
					t.Fatalf("unsafe attribute %q", a.Key)
				}
				if a.Key != "href" && a.Key != "src" {
					continue
				}
				u, err := url.Parse(a.Val)
				if err != nil || u.User != nil {
					t.Fatal("invalid extracted URL")
				}
				if a.Key == "src" {
					if u.Scheme != "https" || u.Hostname() == "" || u.Fragment != "" {
						t.Fatal("unsafe image URL")
					}
				} else if u.Scheme != "https" && u.Scheme != "http" && u.Scheme != "mailto" && !strings.HasPrefix(a.Val, "#") {
					t.Fatal("unsafe link URL")
				}
			}
		}
	})
}
