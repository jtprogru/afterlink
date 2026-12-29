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

func TestSubstackProfileSnapshot(t *testing.T) {
	const profile = "https://substack.com/@writer/p-42"
	const post = "https://writer.substack.com/p/storage"
	const preload = `<script id="preloads-json" type="application/json">{"post":{"id":42,"canonical_url":"` + post + `"}}</script>`
	const head = `<link rel="canonical" href="` + post + `"><meta property="og:url" content="` + post + `"><meta property="og:type" content="article">`
	free := strings.Replace(substackFree, blogURL, post, 1)
	// Снимку с исходным canonical не нужно доказывать переход на другой хост.
	direct := strings.ReplaceAll(head+free+substackPost, post, profile)
	if _, err := probeGeneric(t, profile, direct); err != nil {
		t.Errorf("прямой адрес: %v", err)
	}
	raw := head + preload + free + substackPost
	d, err := probeGeneric(t, profile, raw)
	if err != nil {
		t.Fatal(err)
	}
	if d.Meta.Title != "Копии" || attr(firstTag(d.Body, "a"), "href") != "https://writer.substack.com/guide" {
		t.Fatal("ссылки должны разрешаться относительно страницы публикации")
	}
	for name, bad := range map[string]string{
		"missing":          strings.Replace(raw, preload, "", 1),
		"duplicate":        preload + raw,
		"wrong id":         strings.Replace(raw, `"id":42`, `"id":43`, 1),
		"wrong host":       strings.ReplaceAll(raw, "writer.substack.com", "other.substack.com"),
		"wrong canonical":  strings.Replace(raw, post, post+"-other", 1),
		"wrong og":         strings.Replace(raw, `content="`+post, `content="`+post+"-other", 1),
		"wrong jsonld":     strings.Replace(raw, `"url":"`+post, `"url":"`+post+"-other", 1),
		"no access marker": head + preload + substackPost,
		"generic fallback": head + preload + `<article><h1>Анонс</h1><div class="entry-content">` + blogText + `</div></article>`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := probeGeneric(t, profile, bad); err == nil {
				t.Fatal("принята неподтверждённая публикация")
			}
		})
	}
	if _, err := probeGeneric(t, profile, strings.Replace(raw, "true", "false", 1)); !errors.Is(err, ErrPaywall) {
		t.Fatal("не распознан платный анонс", err)
	}
}

func TestGenericSubstackSections(t *testing.T) {
	const sections = `<h1 class="header-anchor-post">Оглавление</h1>` + blogText + `
		<h1 class="header-anchor-post">Надёжность</h1>
		<h1 class="header-anchor-post">Инженерия</h1>
		<h1 class="header-anchor-post">Мышление</h1><p>Конец книги</p>`
	page := strings.Replace(substackPost, blogText, sections, 1)
	d, err := probeGeneric(t, blogURL, substackHead+substackFree+page)
	if err != nil {
		t.Fatal(err)
	}
	if d.Meta.Title != "Копии" {
		t.Fatal(d.Meta.Title)
	}
	md, err := article.Markdown(t.Context(), d.Body)
	if err != nil {
		t.Fatal(err)
	}
	reader, err := article.Reader(d.Body, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, heading := range []string{"Оглавление", "Надёжность", "Инженерия", "Мышление"} {
		if strings.Count(string(md), "## "+heading) != 1 || strings.Count(string(reader), "<h2>"+heading+"</h2>") != 1 {
			t.Errorf("потерян или продублирован раздел %q: %s, %s", heading, md, reader)
		}
	}
	for _, out := range []string{string(md), string(reader)} {
		if !strings.Contains(out, "Конец книги") || strings.Contains(out, "Копии") {
			t.Error(out)
		}
	}
}

func TestGenericSubstackTitleConflict(t *testing.T) {
	const title = `<h1 class="post-title">Копии</h1>`
	const section = `<h1 class="header-anchor-post">Раздел</h1>`
	for _, tc := range []struct{ name, post string }{
		{"two titles", strings.Replace(substackPost, title, title+title, 1)},
		{"section outside body", strings.Replace(substackPost, title, title+section, 1)},
		{"second title marked as section", strings.Replace(substackPost, blogText, `<h1 class="post-title header-anchor-post">Ещё</h1>`+blogText, 1)},
		{"unmarked heading", strings.Replace(substackPost, blogText, `<h1>Ещё</h1>`+blogText, 1)},
		{"no post title", strings.Replace(substackPost, title, `<h1>Издание</h1>`, 1)},
		{"wrong header", strings.Replace(substackPost, "post-header", "other", 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, err := probeGeneric(t, blogURL, substackHead+substackFree+tc.post)
			if d != nil || err == nil || err.Error() != "не удалось однозначно определить заголовок статьи" {
				t.Fatalf("ожидалась ошибка выбора заголовка, получено %v", err)
			}
		})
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
