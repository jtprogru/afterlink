package source

import (
	"errors"
	"strings"
	"testing"

	"github.com/jtprogru/afterlink/internal/article"
)

func probeGeneric(t *testing.T, rawURL, page string) (*Document, error) {
	t.Helper()
	a := address(t, rawURL)
	if !a.IsGeneric() {
		t.Fatal("ожидался общий адрес", a)
	}
	return Extract(t.Context(), a, []byte(page))
}

func TestGenericLayouts(t *testing.T) {
	const post = `<article><header><div><h1>Копии</h1></div></header><div class="entry-content">BODY</div></article>`
	const card = `<article><h2><a href="/other">noise</a></h2></article>`
	const short = `<article><h1>noise</h1><div itemprop="articleBody"><p>noise</p></div></article>`
	checkBlogLayouts(t, probeGeneric,
		blogLayout{"related grid", blogURL, `<main>` + post + `<div class="grid related-articles">` + strings.Repeat(card, 6) + `</div></main>`},
		blogLayout{"related inside body", blogURL, strings.Replace(post, "BODY", `BODY<section class="related-posts">`+strings.Replace(post, "BODY", blogText, 1)+`</section>`, 1)},
		blogLayout{"unmarked cards", blogURL, short + post + card},
		blogLayout{"unmarked cards reversed", blogURL, card + post + short},
		blogLayout{"main with related articles", blogURL, `<main><h1>Копии</h1><div class="entry-content">BODY</div><div class="related-articles">` + card + `</div></main>`},
		blogLayout{"plain", "https://plain.example/P?x=2&x=1", `<article><h1>Копии</h1>BODY<footer>noise</footer></article>`},
		blogLayout{"agora", blogURL, `<meta property="og:type" content="article"><main><div><h1><div>Копии</div></h1></div>
			<section><div class="agora-body"><div class="page-content">BODY</div></div><div>noise</div></section>
			<section><h2>noise</h2></section></main>`},
		blogLayout{"markdown", blogURL, `<main><h1><a href="/posts/">noise</a></h1><h1>Копии</h1><div class="markdown">BODY</div></main>`},
		blogLayout{"markdown body", blogURL, `<main><h1>Копии</h1><div class="markdown-body">BODY</div><footer><article>noise</article></footer></main>`},
		blogLayout{"article content", blogURL, `<main><article><div class="post-content"><header><h1>Копии</h1></header><div class="article-content">BODY</div></div></article><article><div></div></article></main>`},
	)
}

func TestGenericIllustrations(t *testing.T) {
	for _, tc := range []struct{ name, markup, want string }{
		{"lazy", `<img src="data:image/gif;base64,AAAA" data-src="//cdn.example/a.png">`, "https://cdn.example/a.png"},
		{"placeholder", `<img src="/pixel.gif" data-lazy-src="../diagram.jpg">`, "https://notes.example/diagram.jpg"},
		{"original", `<img data-original="/full.png">`, "https://notes.example/full.png"},
		{"widths", `<img srcset="/big.jpg 1280w, /small.jpg 320w">`, "https://notes.example/big.jpg"},
		{"density", `<img src="/pixel.gif" data-srcset="/plain.png 1x, /large.png?w=2,3 2x">`, "https://notes.example/large.png?w=2,3"},
		{"picture", `<picture><source type="image/avif" srcset="/x.avif"><source type="image/webp" srcset="/x.webp 1x"><img></picture>`, "https://notes.example/x.webp"},
		{"fallback", `<img data-src="javascript:bad()" src="/ok.png">`, "https://notes.example/ok.png"},
		{"private placeholder", `<img data-src="https://127.0.0.1/x" src="/ok.png">`, "https://notes.example/ok.png"},
		{"unsafe", `<img data-src="file:///private" srcset="data:image/gif;base64,AAAA 1x, http://not.example/img 2x">`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := blogHead + `<article><h1>Копии</h1><div class="entry-content">` + blogText + `<figure>` + tc.markup + `<figcaption>Подпись</figcaption></figure></div></article>`
			d, err := probeGeneric(t, blogURL, raw)
			if err != nil {
				t.Fatal(err)
			}
			img := firstTag(d.Body, "img")
			if img == nil || attr(img, "src") != tc.want || hasAttr(img, "srcset") || firstTag(d.Body, "source") != nil {
				t.Fatalf("получен адрес %q, нужен %q", attr(img, "src"), tc.want)
			}
		})
	}
}

func TestGenericRefusals(t *testing.T) {
	checkBlogRefusals(t, probeGeneric, "main", ErrUnverifiedID)
	const markedMain = blogHead + `<meta property="og:type" content="article"><main><h1>Копии</h1>`
	const pageContent = `<div class="page-content">` + blogText + `</div>`
	const agora = `<div class="agora-body">` + pageContent + `</div>`
	post := `<article><h1>Копии</h1>` + blogText + `</article>`
	for _, tc := range []struct {
		name, raw string
		want      error
	}{
		{"empty", "", ErrHTML},
		{"depth", blogHead + post + strings.Repeat("<div>", maxDepth+1), ErrHTMLLimit},
		{"two canonical", blogHead + blogHead + post, ErrUnverifiedID},
		{"empty canonical", `<link rel="canonical" href="">` + post, ErrUnverifiedID},
		{"hidden duplicate", blogHead + post + `<aside hidden><link rel="canonical" href="/posts/storage"></aside>`, ErrUnverifiedID},
		{"hidden canonical", `<link hidden rel="canonical" href="/posts/storage"><meta property="og:url" content="/posts/storage">` + post, ErrUnverifiedID},
		{"hidden conflict", blogHead + post + `<aside hidden><meta name="og:url" content="/other"></aside>`, ErrMismatchedID},
		{"query", blogHead + post + `<meta property="og:url" content="/posts/storage?a=1">`, ErrMismatchedID},
		{"slash", strings.Replace(blogHead, "storage", "storage/", 1) + post, ErrMismatchedID},
		{"host", strings.Replace(blogHead, "/posts", "https://elsewhere.example/posts", 1) + post, ErrMismatchedID},
		{"conflict before paywall", blogHead + post + `<aside class="paywall"><link rel="canonical" href="/other"></aside>`, ErrMismatchedID},
		{"missing before paywall", `<meta property="og:url" content="/posts/storage">` + post + `<aside class="paywall"></aside>`, ErrUnverifiedID},
		{"two titles", blogHead + strings.Replace(post, blogText, `<h1>Ещё</h1>`+blogText, 1), ErrNoContent},
		{"linked heading", blogHead + strings.Replace(post, blogText, `<h1><a href="/posts/storage">Ещё</a></h1>`+blogText, 1), ErrNoContent},
		{"unrelated heading", blogHead + strings.Replace(post, blogText, `<h1><a href="/elsewhere/">Ещё</a></h1>`+blogText, 1), ErrNoContent},
		{"ambiguous wrapper", blogHead + `<article><div class="post-content"><h1>Копии</h1>` + blogText + `<div class="article-content">` + blogText + `</div></div></article>`, ErrNoContent},
		{"plain page content", markedMain + pageContent + `</main>`, ErrNoContent},
		{"agora without article marker", blogHead + `<main><h1>Копии</h1>` + agora + `</main>`, ErrNoContent},
		{"indirect agora child", markedMain + `<div class="agora-body"><div>` + pageContent + `</div></div></main>`, ErrNoContent},
		{"two agora blocks", markedMain + agora + agora + `</main>`, ErrNoContent},
		{"two markdown blocks", blogHead + `<main><h1>Копии</h1>` + strings.Repeat(`<div class="markdown-body">`+blogText+`</div>`, 2) + `</main>`, ErrNoContent},
		{"body includes title", blogHead + `<article><div class="post-content"><h1>Копии</h1>` + blogText + `</div></article>`, ErrNoContent},
		{"two mains", blogHead + strings.Repeat(`<main><h1>Копии</h1><div class="entry-content">`+blogText+`</div></main>`, 2), ErrNoContent},
		{"cards", blogHead + `<article><h1>Публикации</h1>` + strings.Repeat(`<section><h2><a href="/item">Заголовок</a></h2>`+blogText+`</section>`, 2) + `</article>`, ErrNoContent},
		{"teaser", blogHead + `<div class="teaser">` + post + `</div>`, ErrNoContent},
		{"excerpt inside", blogHead + strings.Replace(post, blogText, `<div class="excerpt">`+blogText+`</div>`, 1), ErrNoContent},
		{"subscription", blogHead + post + `<aside>Subscribe to continue reading</aside>`, ErrPaywall},
		{"sign in", blogHead + post + `<form>Чтобы дочитать статью, <a href="/login">войдите</a></form>`, ErrPaywall},
		{"short note", blogHead + `<article><h1>Новость</h1><p>Релиз готов.</p><p>Обновитесь сегодня.</p></article>`, ErrNoContent},
		{"js shell", blogHead + `<main>Включите JavaScript<script>load()</script></main>`, ErrNoContent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, err := probeGeneric(t, blogURL, tc.raw)
			if d != nil || !errors.Is(err, tc.want) {
				t.Errorf("получено %v, ожидалось %v", err, tc.want)
			}
		})
	}
}

func TestGenericArticleChoice(t *testing.T) {
	const post = `<article><h1>Копии</h1><div class="entry-content">` + blogText + `</div></article>`
	const card = `<article><h2>Другая запись</h2></article>`
	const bare = `<article><h1>Копии</h1>` + blogText + `</article>`
	for _, tc := range []struct {
		name, body string
		want       error
	}{
		{"only recommendations", `<div class="related-articles">` + post + `</div>`, ErrNoContent},
		{"only cards", card + card, ErrNoContent},
		{"bare with cards", bare + card, ErrNoContent},
		{"nested", `<article><h1>Раздел</h1>` + post + `</article>`, ErrNoContent},
		{"teaser", `<div class="teaser">` + post + `</div>` + card, ErrNoContent},
		{"conflict in recommendations", post + `<div class="related-articles"><meta property="og:url" content="/other"></div>`, ErrMismatchedID},
		{"gate in recommendations", post + `<div class="related-articles"><form><input type="password"></form></div>`, ErrPaywall},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if d, err := probeGeneric(t, blogURL, blogHead+tc.body); d != nil || !errors.Is(err, tc.want) {
				t.Fatalf("ожидался отказ %v, получено %v", tc.want, err)
			}
		})
	}
	for _, other := range []string{bare, strings.Replace(post, blogText, blogText+blogText, 1)} {
		_, err := probeGeneric(t, blogURL, blogHead+post+other)
		if !errors.Is(err, ErrNoContent) || !strings.Contains(err.Error(), "однозначно") {
			t.Errorf("ожидался отказ из-за неоднозначности, получено %v", err)
		}
	}
}

func TestGenericAside(t *testing.T) {
	const note = `<aside aria-labelledby="restore"><h3 id="restore">Проверка копии</h3><p>Откройте архив отдельно.</p></aside>`
	const extra = `<aside aria-labelledby="other"><h3 id="unrelated">noise</h3><p>noise</p></aside>
		<aside aria-labelledby="ad" class="advertisement"><h3 id="ad">noise</h3><p>noise</p></aside>
		<aside aria-labelledby="hidden" hidden><h3 id="hidden">noise</h3><p>noise</p></aside>
		<aside aria-labelledby="promo"><a href="/buy">noise</a></aside>`
	raw := blogHead + `<main><h1>Копии</h1><div class="entry-content">` + blogText + note + extra + `</div></main>`
	d, err := probeGeneric(t, blogURL, raw)
	if err != nil {
		t.Fatal(err)
	}
	md, err := article.Markdown(t.Context(), d.Body)
	if err != nil {
		t.Fatal(err)
	}
	reader, err := article.Reader(d.Body, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, out := range []string{string(md), string(reader)} {
		if strings.Count(out, "Проверка копии") != 1 || strings.Count(out, "Откройте архив отдельно.") != 1 || strings.Contains(out, "noise") {
			t.Fatal(out)
		}
	}
}

func TestGenericProse(t *testing.T) {
	const preview = `<p>В первом выпуске разберём, как сохранить любимые статьи на диске и получить к ним доступ без подключения к сети.</p>
		<p>Следующий материал посвятим проверке архива. Покажем, как заметить повреждение данных и не потерять предыдущую копию.</p>
		<p>Все примеры и подробное описание настроек появятся вместе с полным текстом руководства в конце следующей недели.</p>`
	const note = `<p>Вчера я отключил сеть и открыл сохранённую статью. Текст загрузился сразу, а вместо графиков появились подписи.</p>
		<p>Я подключился к сети, сохранил иллюстрации и повторил проверку без соединения. Теперь все графики видны и без интернета.</p>`
	for _, tc := range []struct {
		name, head, attrs, body string
		want                    error
	}{
		{"announcement", "", `class="entry-content"`, preview, ErrNoContent},
		{"unmarked note", "", `class="entry-content"`, note, ErrNoContent},
		{"hidden section", "", `class="entry-content"`, preview + `<div class="comments"><h2>Обсуждение</h2></div>`, ErrNoContent},
		{"empty section", "", `class="entry-content"`, preview + `<h2></h2>`, ErrNoContent},
		{"article meta", `<meta property="og:type" content="article">`, `class="entry-content"`, note, nil},
		{"article body", "", `itemprop="articleBody"`, note, nil},
		{"section", "", `class="entry-content"`, `<h2>Проверка</h2>` + note, nil},
		{"marked preview", `<meta property="og:type" content="article">`, `itemprop="articleBody" class="teaser"`, preview, ErrNoContent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := blogHead + tc.head + `<article><h1>Архив</h1><div ` + tc.attrs + `>` + tc.body + `</div></article>`
			d, err := probeGeneric(t, blogURL, raw)
			if !errors.Is(err, tc.want) || (d == nil) != (tc.want != nil) {
				t.Fatalf("получено %v, ожидалось %v", err, tc.want)
			}
			if d != nil && !strings.Contains(text(d.Body), "все графики видны") {
				t.Error("потерян конец заметки")
			}
		})
	}
}

func TestGenericBoundary(t *testing.T) {
	post := `<article><h1>Копии</h1><div class="entry-content">` + blogText + `</div></article>`
	if _, err := probeGeneric(t, blogURL, `<link rel="canonical" href="/posts/storage#top">`+post); err != nil {
		t.Fatal(err)
	}
	if _, err := probeGeneric(t, blogURL, blogHead+post+`<aside>Subscribe to our newsletter</aside>`); err != nil {
		t.Fatal("рассылка не ограничивает чтение", err)
	}
	forged := address(t, blogURL)
	forged.ExternalKey = "wrong"
	if _, err := Extract(t.Context(), forged, []byte(blogHead+post)); !errors.Is(err, errURL) {
		t.Fatal("подмена общего ключа", err)
	}
	a := address(t, stackURL)
	page := []byte(`<link rel="canonical" href="` + stackURL + `">` + post)
	if _, err := Extract(t.Context(), a, page); !errors.Is(err, ErrNoContent) {
		t.Fatal("отказ специального правила нельзя обходить", err)
	}
	a.ExternalKey = "wrong"
	if _, err := Extract(t.Context(), a, page); !errors.Is(err, errURL) {
		t.Fatal("подмена ключа", err)
	}
}
