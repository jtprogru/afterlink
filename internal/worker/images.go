package worker

import (
	"github.com/jtprogru/afterlink/internal/article"
	"github.com/jtprogru/afterlink/internal/httpclient"
	"github.com/jtprogru/afterlink/internal/source"
	"golang.org/x/net/html"
)

func imageSources(doc *source.Document, addr source.Address) (urls []string, found, duplicates, skipped int) {
	var withSource int
	for n := range doc.Body.Descendants() {
		if n.Type != html.ElementNode || n.Data != "img" || n.Namespace != "" {
			continue
		}
		found++
		for _, a := range n.Attr {
			if a.Key == "src" && a.Val != "" {
				withSource++
				break
			}
		}
	}
	all := article.Images(doc.Body)
	duplicates = withSource - len(all)
	for _, raw := range all {
		if len(urls) == 100 {
			break
		}
		if _, err := httpclient.ValidateImageURL(addr, raw); err == nil {
			urls = append(urls, raw)
		}
	}
	return urls, found, duplicates, found - duplicates - len(urls)
}
