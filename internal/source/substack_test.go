package source

import (
	"errors"
	"strings"
	"testing"

	"github.com/jtprogru/afterlink/internal/article"
)

const substackHead = blogHead + `<meta property="og:type" content="article">`
const substackFree = `<script type="application/ld+json">{"@type":"NewsArticle","url":"` + blogURL + `","isAccessibleForFree":true}</script>`
const substackPost = `<h1>Издание</h1><article class="typography newsletter-post post">
	<div class="post-header"><h1 class="post-title">Копии</h1></div>
	<div><div class="dt-post-body"><div class="available-content"><div class="body markup">` + blogText + `</div></div></div></div>
	<div>Комментарии</div></article>`

func TestGenericSubstack(t *testing.T) {
	d, err := probeGeneric(t, blogURL, substackHead+substackFree+substackPost)
	if err != nil {
		t.Fatal(err)
	}
	md, err := article.Markdown(t.Context(), d.Body)
	if err != nil || d.Meta.Title != "Копии" || !strings.Contains(string(md), "оставляем в конце") || strings.Contains(string(md), "Комментарии") {
		t.Fatalf("%v: %s, %s", err, d.Meta.Title, md)
	}
}

func TestGenericSubstackWidgets(t *testing.T) {
	const widgets = `<div data-component-name="SubscribeWidget">noise</div>
		<div data-component-name="EmbeddedPublicationToDOMWithSubscribe"><img src="/logo.png">noise</div>
		<div data-component-name="CaptionedButtonToDOM">noise<a href="/p/post?x=1&amp;action=share">Share</a></div>
		<p data-component-name="ButtonCreateButton"><a href="/guide">Скачать пример</a></p>
		<div data-component-name="DigestPostEmbed"><a href="/other"><img src="/thumb.jpg">Ещё статья</a></div>`
	page := strings.Replace(substackPost, blogText, blogText+widgets, 1)
	d, err := probeGeneric(t, blogURL, substackHead+substackFree+page)
	if err != nil {
		t.Fatal(err)
	}
	md, err := article.Markdown(t.Context(), d.Body)
	text := string(md)
	if err != nil || strings.Contains(text, "noise") || strings.Contains(text, "Share") || firstTag(d.Body, "img") != nil ||
		!strings.Contains(text, "Скачать пример") || !strings.Contains(text, "[Ещё статья](https://notes.example/other)") {
		t.Fatalf("%v: %s", err, md)
	}
}

func TestGenericSubstackImages(t *testing.T) {
	const original = "https://substack-post-media.s3.amazonaws.com/public/images/test.png"
	const images = `<img src="https://substackcdn.com/image/fetch/https%3A%2F%2Fother.example%2Fpic" data-attrs="{&quot;src&quot;:&quot;` + original + `&quot;}">
		<img data-attrs='{"src":"https://127.0.0.1/pic"}'><img data-attrs='{"src":"https://cdn.example/pic?token=private"}'>
		<img data-attrs='{"src":"https://cdn.example/a%2Fb"}'><img data-attrs='broken' src="/fallback.png">`
	page := strings.Replace(substackPost, blogText, blogText+images, 1)
	d, err := probeGeneric(t, blogURL, substackHead+substackFree+page)
	if err != nil {
		t.Fatal(err)
	}
	if urls := article.Images(d.Body); len(urls) != 2 || urls[0] != original || urls[1] != "https://notes.example/fallback.png" {
		t.Fatalf("адреса иллюстраций: %v", urls)
	}
}

func TestGenericSubstackRefusals(t *testing.T) {
	paid := strings.Replace(substackFree, "true", "false", 1)
	const body = `<div class="body markup">` + blogText + `</div>`
	for _, tc := range []struct {
		name, raw string
		want      error
	}{
		{"paid preview", paid + substackPost, ErrPaywall},
		{"short paid preview", paid + strings.Replace(substackPost, blogText, `<p>Анонс</p>`, 1), ErrPaywall},
		{"short free preview", substackFree + strings.Replace(substackPost, blogText, `<p>Анонс</p>`, 1), ErrNoContent},
		{"no metadata", substackPost, ErrNoContent},
		{"no access marker", strings.Replace(substackFree, `,"isAccessibleForFree":true`, "", 1) + substackPost, ErrNoContent},
		{"gate inside widget", substackFree + strings.Replace(substackPost, blogText, blogText+`<div data-component-name="SubscribeWidget">Subscribe to continue reading</div>`, 1), ErrPaywall},
		{"other article", strings.Replace(substackFree, blogURL, blogURL+"-other", 1) + substackPost, ErrMismatchedID},
		{"conflicting access", substackFree + paid + substackPost, ErrPaywall},
		{"incomplete layout", substackFree + strings.Replace(substackPost, "available-content", "other", 1), ErrNoContent},
		{"two bodies", substackFree + strings.Replace(substackPost, body, body+body, 1), ErrNoContent},
		{"other body", substackFree + strings.Replace(substackPost, "Комментарии", `<div class="entry-content">`+blogText+`</div>`, 1), ErrNoContent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if d, err := probeGeneric(t, blogURL, substackHead+tc.raw); d != nil || !errors.Is(err, tc.want) {
				t.Fatalf("получено %v, ожидалось %v", err, tc.want)
			}
		})
	}
}
