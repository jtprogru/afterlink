package feeds

import (
	"slices"
	"strings"
	"testing"
)

func TestDiscoverLinks(t *testing.T) {
	base, err := NormalizeURL("https://news.example/section/blog")
	must(t, err)
	for _, tc := range []struct {
		html  string
		paths []string
	}{
		{`<a title="RSS" href="/section/blog.rss"><svg/></a>`, []string{"/section/blog.rss"}},
		{`<LINK REL="alternate canonical" TYPE="application/atom+xml" HREF="atom.xml"><a href="/section/atom.xml" title="Atom"></a><link rel="alternate" type="application/rss+xml" href="/feed">`, []string{"/section/atom.xml", "/feed"}},
		{`<a href="https://NEWS.example/a.rss">Feed</a><a href="/b" aria-label="RSS"></a>`, []string{"/a.rss", "/b"}},
		{`<script>"<a href='/fake.rss'>"</script><link rel="stylesheet" href="/x.rss"><a href="/article">RSS news</a>`, nil},
		{`<base href="https://other.example/"><a href="/feed.rss">`, nil},
		{`<a title="RSS" href="/section/blog"><a title="RSS" href="/rss?token=PRIVATE"><a title="RSS" href="https://news.example.evil.example/feed"><a title="RSS" href="//other.example/feed"><a title="Atom" href="http://news.example/unsafe"><a title="RSS" href="javascript:alert(0)">`, nil},
		{strings.Repeat(`<a href="/a.rss">`, 15), []string{"/a.rss"}},
	} {
		var want []string
		for _, path := range tc.paths {
			want = append(want, "https://news.example"+path)
		}
		if got := DiscoverLinks(base, []byte(tc.html)); !slices.Equal(got, want) {
			t.Fatalf("получено %q, ожидалось %q", got, want)
		}
	}
}
