package source

import (
	"strings"
	"testing"
)

const (
	redditURL  = "https://www.reddit.com/r/Example_sub/comments/1ab2cd3/test_post/"
	redditHead = `<link rel="canonical" href="` + redditURL + `">`
	redditBody = `<div slot="text-body"><div class="md prose"><p>Текст <strong>поста</strong></p></div></div>`
	redditPost = `<shreddit-post id="t3_1ab2cd3" post-title="Заголовок" author="writer" created-timestamp="2026-03-01T10:00:00Z">` + redditBody + `</shreddit-post>`
)

func TestResolveReddit(t *testing.T) {
	want := Address{Adapter: "www.reddit.com", ExternalKey: "1ab2cd3", URL: redditURL}
	for _, raw := range []string{redditURL, strings.TrimSuffix(redditURL, "/"), redditURL + "?utm_source=share&utm_medium=web&utm_campaign=test#read"} {
		if got := address(t, raw); got != want {
			t.Errorf("адрес поста: %+v", got)
		}
	}
	other := address(t, "https://www.reddit.com/r/Example_sub/comments/1AB2CD3/другой_заголовок/")
	if other.ArticleID() != want.ArticleID() || address(t, other.URL) != other {
		t.Fatal(other)
	}
	checkGenericHost(t, strings.Replace(redditURL, ".com", ".com.example", 1))
	for _, raw := range []string{
		strings.Replace(redditURL, "www.", "", 1), strings.Replace(redditURL, "www.", "old.", 1),
		strings.Replace(redditURL, "1ab2cd3", "t3_1ab2cd3", 1),
		strings.Replace(redditURL, "1ab2cd3", strings.Repeat("a", 3000), 1),
		strings.TrimSuffix(redditURL, "test_post/"), redditURL + "abc123/", redditURL + "extra/path/", redditURL + "/",
		redditURL + "?comment=abc123", redditURL + "?utm_source=share&con%74ext=3", redditURL + "?utm_source=share;comment=abc123", redditURL + "?sort=new",
	} {
		if _, err := Resolve(raw); err == nil {
			t.Errorf("не ссылка на пост: %s", raw)
		}
	}
}

func TestExtractReddit(t *testing.T) {
	noise := `<shreddit-comment><div class="md">noise</div></shreddit-comment><script>noise</script>`
	post := strings.Replace(redditPost, "</p>", "</p>"+noise, 1)
	post = strings.Replace(post, "</shreddit-post>", `<div class="md">noise</div></shreddit-post>`, 1)
	m, body := readDocument(t, redditURL, redditHead+`<main>`+post+noise+`</main><aside>`+redditPost+`</aside>`)
	if m.Title != "Заголовок" || m.Author != "writer" || m.PublishedAt != "2026-03-01T10:00:00Z" || !strings.Contains(body, `<p>Текст <strong>поста</strong></p>`) {
		t.Fatal(m, body)
	}
}

func TestExtractRedditLink(t *testing.T) {
	const head = `<meta property="og:url" content="` + redditURL + `">`
	const post = `<shreddit-post id="t3_1ab2cd3" post-type="link" content-href="URL"><h1 slot="title">Ссылка</h1></shreddit-post>`
	const target = "https://example.org/article"
	m, body := readDocument(t, redditURL, head+strings.Replace(post, "URL", target, 1))
	if m.Title != "Ссылка" || !strings.Contains(body, `<a href="`+target+`">`+target+`</a>`) {
		t.Fatal(m, body)
	}
	for _, raw := range []string{"javascript:alert(1)", "http://example.org/", "//example.org/", "https://user@example.org/", "https://localhost/", "https://router.local/", "https://127.0.0.1/", "https://[::1]/", "https://example.org/?token=private", redditURL} {
		if _, err := Extract(t.Context(), address(t, redditURL), []byte(head+strings.Replace(post, "URL", raw, 1))); err == nil {
			t.Errorf("не внешняя публичная ссылка: %s", raw)
		}
	}
}

func TestExtractRedditRefusals(t *testing.T) {
	a := address(t, redditURL)
	replace := func(old, new string) string { return redditHead + strings.Replace(redditPost, old, new, 1) }
	for name, raw := range map[string]string{
		"no witness":      redditPost,
		"wrong canonical": strings.Replace(redditHead, "1ab2cd3", "other", 1) + redditPost,
		"challenge":       redditHead + `<h1>Verify you are human</h1><script>` + redditPost + `</script>`,
		"wrong post":      replace("t3_1ab2cd3", "t3_123"),
		"duplicate":       redditHead + redditPost + redditPost,
		"recommendation":  redditHead + `<main>Лента</main>` + redditPost,
		"comment":         redditHead + `<shreddit-comment>` + redditPost + `</shreddit-comment>`,
		"feed":            redditHead + `<shreddit-feed><main>` + redditPost + `</main></shreddit-feed>`,
		"recommendations": redditHead + `<shreddit-post-recommendations>` + redditPost + `</shreddit-post-recommendations>`,
		"missing title":   replace("Заголовок", ""),
		"missing body":    replace(redditBody, `<div class="md">Рекомендации</div>`),
		"comment body":    replace(redditBody, `<shreddit-comment>`+redditBody+`</shreddit-comment>`),
		"ambiguous body":  replace(redditBody, redditBody+redditBody),
		"missing md":      replace("md prose", "preview"),
		"ambiguous md":    replace("<div class=", `<div class="md">Другое</div><div class=`),
		"empty body":      replace(redditBody, `<div slot="text-body" class="md"><script>Текст</script></div>`),
		"removed":         replace("Текст <strong>поста</strong>", "[removed]"),
		"deleted":         replace("Текст <strong>поста</strong>", "[deleted]"),
		"removed link":    redditHead + `<shreddit-post id="t3_1ab2cd3" post-type="link" post-title="Ссылка" content-href="https://example.org/"><div class="md" slot="text-body">[ Removed by Reddit ]</div></shreddit-post>`,
		"deletion notice": replace("Текст <strong>поста</strong>", "Sorry, this post was deleted by its author."),
		"deleted title":   replace("Заголовок", "[deleted]"),
		"removed flag":    replace("post-title=", `is-removed post-title=`),
		"deleted link":    replace("post-title=", `deleted post-type="link" content-href="https://example.org/" post-title=`),
	} {
		if _, err := Extract(t.Context(), a, []byte(raw)); err == nil {
			t.Errorf("принята неподтверждённая или неполная публикация: %s", name)
		}
	}
}
