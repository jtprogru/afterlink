package source

import (
	"strings"
	"testing"
)

const (
	toptalPostURL = "https://www.toptal.com/developers/android/example-post"
	toptalHead    = `<link rel="canonical" href="` + toptalPostURL + `"><meta property="og:type" content="article">`
	toptalGraph   = `<script type="application/ld+json">{"@graph":[
		{"@type":"Person","@id":"#editor","name":"Редактор"},
		{"@type":"Person","@id":"#person","name":"Автор"},
		{"@type":"Article","@id":"` + toptalPostURL + `#article","author":{"@id":"#person"},
		"datePublished":"2026-12-02T00:00:00-0500","dateModified":"2026-12-02T21:04:51-0500"}]}</script>`
	toptalPost = `<article id="reading-progress-start"><h1>Пример <em>статьи</em></h1>
		<section data-testid="post-content"><div data-testid="body"><div data-cid="blog-post-layout-main-content-3">
		<div class="variable blog_post_body"><div><style>noise</style><p>Текст</p><pre><code class="language-kotlin">val i = 1</code></pre></div></div>
		</div><p>noise: рекомендации</p></div><h2>noise: FAQ</h2></section></article>`
)

func TestExtractToptal(t *testing.T) {
	m, body := readDocument(t, toptalPostURL, toptalHead+`<main>`+toptalGraph+`<article><h1>noise</h1></article>`+toptalPost+`</main>`)
	if m.Title != "Пример статьи" || m.Author != "Автор" || m.PublishedAt != "2026-12-02T00:00:00-05:00" || m.ModifiedAt != "2026-12-02T21:04:51-05:00" {
		t.Errorf("%+v", m)
	}
	if !strings.Contains(body, `<p>Текст</p>`) || !strings.Contains(body, `<pre><code class="language-kotlin">val i = 1</code></pre>`) || strings.Contains(body, "Пример") {
		t.Error(body)
	}
}

func TestExtractToptalOptionalMetadata(t *testing.T) {
	card := `<p data-ga-category="top_author_card" data-ga-label="Author Name"><span aria-hidden="true">By</span><a>Имя</a></p>`
	post := strings.Replace(toptalPost, "</h1>", "</h1>"+card, 1)
	m, _ := readDocument(t, toptalPostURL, toptalHead+post)
	if m.Author != "Имя" || m.PublishedAt != "" || m.ModifiedAt != "" {
		t.Errorf("%+v", m)
	}
	for _, graph := range []string{
		strings.Replace(toptalGraph, `"author":{"@id":"#person"}`, `"author":{"@id":"#unknown"}`, 1),
		strings.Replace(toptalGraph, "Автор", `Ав\u0000тор`, 1),
	} {
		m, _ = readDocument(t, toptalPostURL, toptalHead+strings.ReplaceAll(graph, "-0500", "+2400")+toptalPost)
		if m.Author != "" || m.PublishedAt != "" || m.ModifiedAt != "" {
			t.Errorf("%+v", m)
		}
	}
}

func TestExtractToptalRejectsPreviewAndMismatch(t *testing.T) {
	a := address(t, toptalPostURL)
	for name, page := range map[string]string{
		"no witness":      `<meta property="og:type" content="article">` + toptalGraph + toptalPost,
		"wrong canonical": strings.Replace(toptalHead, "example-post", "another-post", 1) + toptalPost,
		"wrong graph ID":  toptalHead + strings.Replace(toptalGraph, "example-post", "another-post", 1) + toptalPost,
		"listing":         strings.Replace(toptalHead, "article", "website", 1) + toptalPost,
		"teaser":          toptalHead + strings.Replace(toptalPost, "reading-progress-start", "teaser", 1),
		"no body":         toptalHead + strings.Replace(toptalPost, "blog_post_body", "blog_post_body_preview", 1),
		"outside content": toptalHead + strings.Replace(toptalPost, "post-content", "recommended", 1),
		"empty body":      toptalHead + strings.Replace(toptalPost, `<p>Текст</p><pre><code class="language-kotlin">val i = 1</code></pre>`, `<p hidden>Текст</p>`, 1),
		"two articles":    toptalHead + toptalPost + toptalPost,
		"two titles":      toptalHead + strings.Replace(toptalPost, `</h1>`, `</h1><h1>Ещё</h1>`, 1),
		"nested teaser":   toptalHead + strings.Replace(toptalPost, `<section`, `<article><section`, 1),
		"two graphs":      toptalHead + toptalGraph + toptalGraph + toptalPost,
		"two bodies":      toptalHead + strings.Replace(toptalPost, `</section>`, `<div class="blog_post_body">Ещё</div></section>`, 1),
	} {
		if _, err := Extract(t.Context(), a, []byte(page)); err == nil {
			t.Errorf("accepted %s", name)
		}
	}
}
