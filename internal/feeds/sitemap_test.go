package feeds

import (
	"slices"
	"strings"
	"testing"

	"github.com/jtprogru/afterlink/internal/store"
)

const setHead = `<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">`

func urlset(links ...string) string {
	var b strings.Builder
	b.WriteString(setHead)
	for _, link := range links {
		b.WriteString(`<url><loc>` + link + `</loc><lastmod>2026-01-01</lastmod></url>`)
	}
	return b.String() + `</urlset>`
}

func TestSitemapHistory(t *testing.T) {
	scope := store.FeedScope{Host: "habr.com", PathPrefix: "/ru/"}
	probe := sitemapProbe{scope: scope}
	a, b := habr+"42/", habr+"43/"
	for i, version := range []struct {
		xml  string
		want []string
	}{
		{urlset(a), nil}, {urlset(a), nil}, {urlset(b, b), []string{"article:habr.com:43"}},
		{strings.ReplaceAll(urlset(a, b), "2026-01-01", "2026-02-01"), nil},
		{urlset("https://habr.com/ru/companies/example/articles/43/"), nil},
		{urlset(), nil}, {urlset(a), nil},
	} {
		got, err := probe.accept(version.xml)
		if err != nil || !slices.Equal(got, version.want) {
			t.Fatalf("карта %d: %v, %v", i, got, err)
		}
	}
	if len(probe.seen) != 2 {
		t.Fatal("пропавшие ссылки должны оставаться известными")
	}
}

func TestSitemapOrigins(t *testing.T) {
	scope := store.FeedScope{Host: "habr.com", PathPrefix: "/ru"}
	base, err := NormalizeURL("https://feed.example/rss")
	if err != nil {
		t.Fatal(err)
	}
	issue, err := (pollRequest{base: base}).prepareIssue(t.Context(), []store.FeedScope{scope}, []byte(rss(habr+"43/?from=rss")))
	if err != nil || len(issue.Candidates) != 1 {
		t.Fatal(issue, err)
	}
	probe := sitemapProbe{scope: scope}
	if _, err = probe.accept(urlset()); err != nil {
		t.Fatal(err)
	}
	origins := map[string][]string{issue.Candidates[0].Identity: {"RSS"}}
	fresh, err := probe.accept(urlset("https://habr.com/ru/companies/example/articles/43/", habr+"43/"))
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range fresh {
		origins[id] = append(origins[id], "sitemap")
	}
	if len(origins) != 1 || !slices.Equal(origins["article:habr.com:43"], []string{"RSS", "sitemap"}) {
		t.Fatal(origins)
	}
}

func TestSitemapScopeAndFailure(t *testing.T) {
	probe := sitemapProbe{scope: store.FeedScope{Host: "news.example", PathPrefix: "/team"}}
	const article = "https://news.example/team/post"
	for _, bad := range []string{
		`<sitemapindex/>`, `<urlset/>`, `<!DOCTYPE urlset>` + urlset(), urlset() + urlset(),
		urlset(article) + `<`, urlset(article, "//external.example/x"), urlset(article + "?token=private"),
		urlset("https://news.example/team/%2e%2e/test"), setHead + `<url><loc>x</loc><loc>y</loc></url></urlset>`,
		setHead + `<url><loc>` + article + `</loc></url>` + strings.Repeat("<x>", 65) + strings.Repeat("</x>", 65) + `</urlset>`,
		setHead + strings.Repeat(`<url><loc>`+article+`</loc></url>`, 1001) + `</urlset>`, strings.Repeat(" ", 5<<20) + urlset(),
	} {
		if _, err := probe.accept(bad); err == nil || probe.seen != nil {
			t.Fatal("ошибка XML изменила границу")
		}
	}
	if _, err := probe.accept(urlset("https://news.example/team/old")); err != nil {
		t.Fatal(err)
	}
	if _, err := probe.accept(urlset(article) + "garbage"); err == nil {
		t.Fatal("принята часть карты")
	}
	fresh, err := probe.accept(urlset(article, "https://news.example/team-two/x", "https://sub.news.example/team/x"))
	if err != nil || !slices.Equal(fresh, []string{"article:news.example:url-v1:" + Digest(article)}) || len(probe.seen) != 2 {
		t.Fatal(fresh, err)
	}
}
