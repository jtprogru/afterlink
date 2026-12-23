package article

import (
	"crypto/sha256"
	"encoding/hex"

	"golang.org/x/net/html"
)

// Images returns distinct normalized sources in document order. The worker
// applies the adapter's host policy and download limits before fetching.
func Images(body *html.Node) []string {
	var urls []string
	seen := make(map[string]bool)
	for n := range body.Descendants() {
		if n.Type != html.ElementNode || n.Namespace != "" || n.Data != "img" {
			continue
		}
		if src := markdownAttr(n, "src"); src != "" && !seen[src] {
			seen[src] = true
			urls = append(urls, src)
		}
	}
	return urls
}

func ImageHash(url string) string {
	sum := sha256.Sum256([]byte(url))
	return hex.EncodeToString(sum[:])
}
