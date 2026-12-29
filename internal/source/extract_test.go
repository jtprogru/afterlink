package source

import (
	"bytes"
	"context"
	"errors"
	"net/url"
	"slices"
	"strings"
	"testing"

	"golang.org/x/net/html"
)

const sample = `<article data-article-id="42"><h1>Пример</h1><div id="post-content-body">Текст</div></article>`

func address(t testing.TB, raw string) Address {
	t.Helper()
	a, err := Resolve(raw)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func readDocument(t *testing.T, rawURL, page string) (Metadata, string) {
	t.Helper()
	d, err := Extract(t.Context(), address(t, rawURL), []byte(page))
	if err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	if err := html.Render(&out, d.Body); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "noise") {
		t.Errorf("unwanted content: %s", out.String())
	}
	return d.Meta, out.String()
}

func TestExtractHabr(t *testing.T) {
	m, body := readDocument(t, "https://habr.com/en/companies/acme/articles/00042", `
	<base href="https://evil.test/"><link rel="alternate CANONICAL" href="/ru/articles/42/">
	<meta property="og:url" content="/en/articles/42">
	<script type="application/ld+json">invalid</script>
	<script type="application/ld+json">{"@type":"Person","dateModified":"2020-12-01T10:00:00Z"}</script>
	<script type="application/ld+json">{"@type":"Article","url":"/ru/articles/12/","dateModified":"2021-12-01T10:00:00Z"}</script>
	<script type="application/ld+json">{"@type":"Article","dateModified":"2022-12-01T10:00:00"}</script>
    <script type="application/ld+json">{"@type":"Article","dateModified":"2022-12-01T10:00:00+24:00"}</script>
	<script type="application/ld+json">{"@type":"Article","url":"https://habr.com/en/articles/42/","dateModified":"2026-03-02T10:30:00+03:00"}</script>
	<nav><h1>noise</h1></nav><article data-article-id="42"><h1>Пример <span>статьи</span></h1>
	<a class="tm-user-info__username">Автор</a><time datetime="2026-03-01T12:00:00Z"></time>
	<a class="tm-hubs-list__link">Python *</a><a class="tm-hubs-list__link">C*</a>
	<a class="tm-publication-hub__link"><span>Go</span><span> * </span></a>
	<div class="tm-article-labels"><span class="publication-label"> Кейс </span><span class="publication-label">Кейс</span><span class="publication-label">Перевод</span></div>
	<span class="tm-article-complexity__label">Средний</span>
	<div class="tm-article-body"><div class="tm-comments">noise</div><div class="tm-ad-banner">noise</div>
	<pre><code class="language-go">sample</code></pre><a href="link">link</a></div></article>`)
	if m.Title != "Пример статьи" || m.Author != "Автор" || m.PublishedAt != "2026-03-01T12:00:00Z" || m.ModifiedAt != "2026-03-02T10:30:00+03:00" || m.Complexity != "Средний" || !slices.Equal(Topics("habr.com", m), []string{"Python", "C*", "Go"}) || !slices.Equal(PublicationTypes("habr.com", m), []string{"Кейс", "Перевод"}) {
		t.Errorf("%+v", m)
	}
	if !strings.Contains(body, `class="language-go"`) || !strings.Contains(body, `href="https://habr.com/en/companies/acme/articles/42/link"`) {
		t.Error(body)
	}
	m, _ = readDocument(t, habrURL, sample)
	if m.ModifiedAt != "" || m.Complexity != "" || len(m.Labels) != 0 {
		t.Errorf("stale metadata %+v", m)
	}
}

func TestHabrBusinessIdentity(t *testing.T) {
	a := address(t, businessURL)
	for _, canonical := range []string{"/ru/publications/621/", "https://habr.com/ru/articles/620/"} {
		page := `<link rel="canonical" href="` + canonical + `"><meta property="og:url" content="` + businessURL + `"><h1>Пример</h1><div id="post-content-body">Текст</div>`
		if _, err := Extract(t.Context(), a, []byte(page)); !errors.Is(err, ErrMismatchedID) {
			t.Errorf("принят чужой canonical %s: %v", canonical, err)
		}
	}
	// Номер из HTML основного Хабра сам по себе не подтверждает площадку.
	if _, err := Extract(t.Context(), address(t, "https://business.habr.com/ru/publications/42/"), []byte(sample)); !errors.Is(err, ErrUnverifiedID) {
		t.Errorf("нужна ссылка на публикацию «Хабр Бизнес»: %v", err)
	}
}

func TestExtractXakep(t *testing.T) {
	for _, class := range []string{"entry__content", "entry-content", "post-content"} {
		m, body := readDocument(t, xakepURL, `<link rel="canonical" href="/2026/12/23/article-name/"><meta property="article:modified_time" content="2026-12-24T11:00:00Z">
		<article class="entry entry--news"><header><h1>Новость</h1><span class="meta__authors"><a>Автор</a></span><time datetime="2026-12-23"></time></header>
		<figure class="entry__cover"><img src="/cover.png"></figure>
		<div class="`+class+`"><div id="current_issue_box">noise</div><aside>noise</aside><p>Абзац</p><a href="/news/">Ещё</a><div class="x-shelf">noise</div></div>
		<footer><div class="tags"><a>Сети</a></div></footer></article>`)
		if m.Title != "Новость" || m.Author != "Автор" || m.PublishedAt != "2026-12-23T00:00:00Z" || m.ModifiedAt != "2026-12-24T11:00:00Z" || !slices.Equal(Topics("xakep.ru", m), []string{"Сети"}) || len(PublicationTypes("xakep.ru", m)) != 0 {
			t.Errorf("%+v", m)
		}
		if !strings.Contains(body, `src="https://xakep.ru/cover.png"`) || !strings.Contains(body, `href="https://xakep.ru/news/"`) || !strings.Contains(body, "Абзац") {
			t.Error(body)
		}
	}
}

func TestExtractMedium(t *testing.T) {
	m, body := readDocument(t, mediumURL, `<meta property="og:url" content="https://alice.medium.com/word-a1b2c3d4e5f6"><link rel="canonical" href="/p/a1b2c3d4e5f6">
	<meta property="article:published_time" content="2026-12-14T05:30:00Z"><article><div>noise</div>
	<section><h1>Story</h1><a data-testid="authorName">Writer</a><button>noise</button>
	<p>First</p><figure><img data-src="//miro.medium.com/image.png" src="data:image/png,...">
	<figcaption>Caption</figcaption></figure></section>
	<section><h2>Second</h2><pre><code>print(1)</code></pre></section><footer>noise</footer></article>`)
	if m.Title != "Story" || m.Author != "Writer" || m.PublishedAt != "2026-12-14T05:30:00Z" || len(m.Hubs)+len(m.Labels) != 0 {
		t.Errorf("%+v", m)
	}
	if strings.Contains(body, "Story") || strings.Contains(body, "Writer") || !strings.Contains(body, "First") || !strings.Contains(body, "Second") || !strings.Contains(body, "Caption") || !strings.Contains(body, `src="https://miro.medium.com/image.png"`) {
		t.Error(body)
	}
	for _, attr := range []string{`data-field="body"`, `itemprop="articleBody"`} {
		_, body := readDocument(t, mediumURL, `<meta property="og:url" content="/p/a1b2c3d4e5f6"><article><h1>Story</h1><section>noise</section><div `+attr+`>Text</div></article>`)
		if !strings.Contains(body, "Text") {
			t.Error(body)
		}
	}
}

func TestExtractPaywall(t *testing.T) {
	for raw, markers := range map[string][]string{
		xakepURL:  {`id="xakepcut"`, `class="xakepcut"`, `class="paycut"`},
		mediumURL: {`id="paywall"`, `class="wall PAYWALL"`, `data-testid="storyPaywallPrompt"`},
	} {
		for _, marker := range markers {
			page := `<link rel="canonical" href="` + raw + `"><article class="entry"><h1>Title</h1><div class="entry-content"><section>Fragment</section><div ` + marker + `>Subscribe</div></div></article>`
			if _, err := Extract(t.Context(), address(t, raw), []byte(page)); !errors.Is(err, ErrPaywall) {
				t.Errorf("%s: %v", marker, err)
			}
		}
	}
}

func TestExtractIdentity(t *testing.T) {
	a := address(t, habrURL)
	for _, page := range []string{
		strings.Replace(sample, ` data-article-id="42"`, "", 1),
		`<article data-article-id="43"></article>` + sample,
		`<link rel="canonical" href="/ru/articles/42/"><meta property="og:url" content="/ru/articles/43/">` + sample,
		`<meta property="og:url" content="` + mediumURL + `">` + sample,
		`<link rel="canonical">` + sample, `<meta property="og:url" content="">` + sample,
		`<link rel="canonical" href="?id=42">` + sample, `<link rel="canonical" href="#here">` + sample,
		`<link rel="canonical" href="/wrong/../ru/articles/42/">` + sample,
		`<link rel="canonical" href="/ru/./articles/42/">` + sample,
		`<link rel="canonical" href="/ru/articles/43/" href="/ru/articles/42/">` + sample,
		`<link rel="canonical" href="https://evil.test/ru/articles/42/">` + sample,
	} {
		if _, err := Extract(t.Context(), a, []byte(page)); err == nil {
			t.Errorf("accepted %s", page)
		}
	}
	a.ExternalKey = "12"
	if _, err := Extract(t.Context(), a, []byte(sample)); err == nil {
		t.Error("accepted inconsistent address")
	}
}

func TestExtractCleanDOM(t *testing.T) {
	for _, hidden := range []string{`<form>Login</form>`, `<script>noise</script>`, `<style>noise</style>`, `<aside>noise</aside>`, `<iframe>noise</iframe>`, `<template>noise</template>`, `<svg><text>noise</text></svg>`, `<p hidden>noise</p>`, `<p aria-hidden="true">noise</p>`, `<p style="DISPLAY: none !important">noise</p>`, `<span style="visibility:hidden">noise</span>`, `<div class="tm-comments">noise</div>`, `<img alt="noise">`, `<!--noise-->`} {
		for _, s := range []string{"Текст", "Пример"} {
			if _, err := Extract(t.Context(), address(t, habrURL), []byte(strings.Replace(sample, s, hidden, 1))); err == nil {
				t.Errorf("accepted hidden %s: %s", s, hidden)
			}
		}
	}
	_, body := readDocument(t, habrURL, strings.Replace(sample, "Текст", `<base href="https://noise.test"><p style="noise" onclick="noise">Текст</p><a href="javascript:noise()" ping="noise">Click</a><a href="http://[">Broken</a><a href="/absolute">Link</a><a href="#anchor">Local</a><a href="https://habr.com/ru/articles/42/#other">Other</a><a href="mailto:a@example.com">Mail</a><img src="//habrastorage.org/test.png" srcset="noise" alt="Подпись">`, 1))
	for _, s := range []string{`<a>Click</a>`, `<a>Broken</a>`, `href="https://habr.com/absolute"`, `href="#anchor"`, `href="#other"`, `href="mailto:a@example.com"`, `src="https://habrastorage.org/test.png"`, `alt="Подпись"`} {
		if !strings.Contains(body, s) {
			t.Errorf("missing %q: %s", s, body)
		}
	}
}

func TestExtractLimits(t *testing.T) {
	a := address(t, habrURL)
	raw := bytes.Repeat([]byte(" "), 20<<20)
	copy(raw, sample)
	if _, err := Extract(t.Context(), a, raw); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string][]byte{
		"large": append(raw, ' '), "depth": []byte(strings.Repeat("<div>", 500) + sample),
		"tokens": []byte(sample + strings.Repeat("<br>", 200000)), "attribute": []byte(sample + `<p title="` + strings.Repeat("a", 1<<20) + `">`),
		"large title": []byte(strings.Replace(sample, "Пример", strings.Repeat("a", 65537), 1)),
		"large hub":   []byte(sample + `<span class="tm-hubs-list__link">` + strings.Repeat("a", 65537) + `</span>`),
		"utf8":        append([]byte(sample), 0xff), "zip": []byte("PK\x03\x04" + sample), "mhtml": []byte("MIME-Version: 1.0\r\nContent-Type: multipart/related\r\n\r\n" + sample),
	} {
		if _, err := Extract(t.Context(), a, data); err == nil {
			t.Errorf("accepted %s", name)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := Extract(ctx, a, []byte(sample)); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestFourthSource(t *testing.T) {
	original := sites
	t.Cleanup(func() { sites = original })
	example := adapter{domain: "example.org", topics: func(m Metadata) []string { return m.Hubs }, publicationTypes: labels, imageHosts: []string{"img.example.org"}, parse: func(u url.URL) (string, string) {
		if u.Host == "example.org" && u.Path == "/story" && u.Query().Get("id") == "42" {
			return "42", "/story?id=42"
		}
		return "", ""
	}, extract: func(p page) (Document, error) {
		return Document{Meta: Metadata{Title: "Example", Hubs: []string{"Robotics"}, Labels: []string{"Research"}}, Body: firstTag(p.root, "main")}, nil
	}}
	sites = register(append(slices.Clone(sites), example)...)
	a := address(t, "https://example.org/story?id=42&ref=ignored#section")
	if a.URL != "https://example.org/story?id=42" || a.ArticleID() == address(t, habrURL).ArticleID() || !slices.Contains(Domains(), example.domain) || !slices.Equal(ImageHosts(a.Adapter), example.imageHosts) {
		t.Fatal(a)
	}
	m, body := readDocument(t, a.URL, `<link rel="canonical" href="/story?id=42"><main>Hi<img src="//img.example.org/img.png"></main>`)
	if !slices.Equal(Topics(a.Adapter, m), []string{"Robotics"}) || !slices.Equal(PublicationTypes(a.Adapter, m), []string{"Research"}) || !strings.Contains(body, `src="https://img.example.org/img.png"`) {
		t.Errorf("%+v %s", m, body)
	}
	example.domain = "another.example.org"
	sites = register(append(sites, example)...)
	if _, err := Resolve(a.URL); err == nil {
		t.Error("ambiguous URL accepted")
	}
	defer func() {
		if recover() == nil {
			t.Error("duplicate registration")
		}
	}()
	register(example, example)
}

func TestExtractNoPreview(t *testing.T) {
	for _, tc := range []struct{ url, page string }{
		{habrURL, `<template><article data-article-id="42"></article></template><h1>Title</h1><div id="post-content-body">Text</div>`},
		{habrURL, `<article data-article-id="42"><div id="post-content-body"><h1>Title</h1></div></article>`},
		{xakepURL, `<link rel="canonical" href="/2026/12/23/article-name/"><article class="entry"><h1>Title</h1><figure class="entry__cover"><figcaption>Cover</figcaption></figure><div class="entry-content"><form>Login</form></div></article>`},
		{mediumURL, `<meta property="og:url" content="/p/a1b2c3d4e5f6"><article><h1>Title</h1><section><div data-testid="byline">By Author</div><button>Follow</button></section></article>`},
	} {
		if _, err := Extract(t.Context(), address(t, tc.url), []byte(tc.page)); err == nil {
			t.Errorf("accepted %s", tc.page)
		}
	}
}

func BenchmarkExtractLimits(b *testing.B) {
	a := address(b, habrURL)
	paragraph := `<p>` + strings.Repeat("a", 640) + `</p>`
	raw := []byte(strings.Replace(sample, "Текст", strings.Repeat(paragraph, (20<<20-len(sample))/len(paragraph)), 1))
	b.ReportAllocs()
	b.SetBytes(int64(len(raw)))
	for b.Loop() {
		if _, err := Extract(b.Context(), a, raw); err != nil {
			b.Fatal(err)
		}
	}
}
