package source

import (
	"errors"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jtprogru/afterlink/internal/article"
	"golang.org/x/net/html"
)

const blogURL = "https://notes.example/posts/storage"
const blogHead = `<link rel="canonical" href="/posts/storage"><meta name="author" content="Автор">
<meta property="article:published_time" content="2026-03-01T10:00:00Z">`
const blogText = `<p>Первый абзац. Когда две копии хранятся на одном диске, отказ диска лишает нас и оригинала, и резервной копии. Поэтому вторую копию храним отдельно.</p>
<h2>Восстановление</h2><pre><code>check --offline</code></pre>
<p>Заранее проверяем восстановление в пустой каталог, затем сверяем состав архива и открываем статью без сети. Ссылку на <a href="/guide">руководство</a> оставляем в конце.</p>`

const stackURL = "https://stackabuse.com/python-logging-basics/"
const atlURL = "https://www.atlassian.com/blog/bitbucket/how-we-accelerated-code-review-in-a-large-monorepo-using-agentic-pipelines"

func TestPublicBlogs(t *testing.T) {
	for _, tc := range []struct{ raw, author, head, body string }{
		{stackURL, "Редактор", `<meta name="twitter:label1" content="Written by"><meta name="twitter:data1" content="Редактор">`,
			`<div class="content">BODY<div data-nosnippet="" id="ad-lead-magnet"><p>noise</p></div><pre><code class="hljs"><span>import</span> logging</code></pre></div><div>noise</div>`},
		{atlURL, "Автор", `<meta name="author" content="Автор"><meta name="twitter:label1" content="Est. reading time"><meta name="twitter:data1" content="8 minutes">`,
			`<div class="post-content wp-block-template-part"><div class="entry-content wp-block-post-content has-global-padding">BODY<figure><img src="https://atlassianblog.wpengine.com/wp-content/uploads/example.webp"></figure></div><p>noise</p></div>`},
	} {
		t.Run(tc.author, func(t *testing.T) {
			a := address(t, tc.raw)
			if a.URL != tc.raw || a.ExternalKey != strings.Trim(strings.TrimPrefix(tc.raw, "https://"+a.Adapter), "/") || address(t, strings.TrimSuffix(tc.raw, "/")+"/?utm_source=feed#read") != a || address(t, strings.TrimSuffix(tc.raw, "/")) != a {
				t.Fatal(a)
			}
			head := `<link rel="canonical" href="` + tc.raw + `"><meta property="og:type" content="article"><meta property="og:url" content="` + tc.raw + `"><meta property="article:published_time" content="2026-03-01T10:00:00Z"><meta property="article:modified_time" content="2026-03-02T10:00:00Z">` + tc.head
			page := head + `<main><h1>Проверка</h1>` + strings.Replace(tc.body, "BODY", blogText, 1) + `</main>`
			m, body := readDocument(t, tc.raw, page)
			if m.Title != "Проверка" || m.Author != tc.author || m.PublishedAt != "2026-03-01T10:00:00Z" || m.ModifiedAt != "2026-03-02T10:00:00Z" || !strings.Contains(body, "оставляем в конце") || tc.raw == stackURL && !strings.Contains(body, "</span> logging") || tc.raw == atlURL && !strings.Contains(body, "example.webp") {
				t.Errorf("%+v %s", m, body)
			}
			for _, bad := range []string{strings.Replace(page, `content="article"`, `content="website"`, 1), strings.Replace(page, blogText, "<p>Анонс</p>", 1), strings.Replace(page, tc.raw, tc.raw+"wrong", 1), strings.Replace(page, blogText, `<div class="paywall">`+blogText+`</div>`, 1)} {
				if _, err := Extract(t.Context(), a, []byte(bad)); err == nil {
					t.Error("принята заглушка или чужая страница")
				}
			}
		})
	}
	for _, raw := range []string{"https://stackabuse.com/about/", "https://stackabuse.com/tools/", "https://stackabuse.com/rss/", "https://stackabuse.com/tag/python/", "https://stackabuse.com/sign-in/", "https://www.stackabuse.com/python-logging-basics/", "https://www.atlassian.com/blog/bitbucket", "https://www.atlassian.com/blog/author/editor", "https://www.atlassian.com/blog/comments/feed", atlURL + "/feed", atlURL + "?preview=true", stackURL + "?token=example", stackURL + "/"} {
		if _, err := Resolve(raw); err == nil {
			t.Errorf("не статья: %s", raw)
		}
	}
}

// Варианты разметки из автономной пробы не дают разрешения на новые сайты.
func blogAdapter(host string, path *regexp.Regexp) adapter {
	return adapter{domain: host, paywall: blogPaywall, parse: func(u url.URL) (string, string) {
		if u.Host != host || !blogURLAllowed(u) || !path.MatchString(u.Path) {
			return "", ""
		}
		return u.Path, u.Path
	}, extract: func(p page) (Document, error) {
		tag := "article"
		if firstTag(p.root, tag) == nil {
			tag = "main"
		}
		return extractBlog(p, tag, func(n *html.Node) bool {
			return token(attr(n, "itemprop"), "articleBody") || class(n, "entry-content") || class(n, "gh-content") || class(n, "post-content")
		})
	}}
}

func registerTestBlogs(t *testing.T) {
	t.Helper()
	original := sites
	t.Cleanup(func() { sites = original })
	sites = register(append(slices.Clone(sites),
		blogAdapter("notes.example", regexp.MustCompile(`^/posts/[a-z0-9-]+$`)),
		blogAdapter("journal.example", regexp.MustCompile(`^/20[0-9]{2}/[a-z0-9-]+/$`)),
	)...)
}

func TestBlogRoutes(t *testing.T) {
	before := make(map[string]Address)
	for _, raw := range []string{habrURL, mediumURL, xakepURL, toptalPostURL} {
		before[raw] = address(t, raw)
	}
	if _, err := Resolve(blogURL); !errors.Is(err, ErrUnsupported) {
		t.Fatal("тестовый сайт разрешён в рабочем реестре")
	}
	registerTestBlogs(t)
	for raw, a := range before {
		if address(t, raw) != a {
			t.Fatal("изменился ключ", raw)
		}
	}
	a := address(t, blogURL+"#read")
	if a.URL != blogURL || a.ExternalKey != "/posts/storage" || a != address(t, a.URL) || len(ImageHosts(a.Adapter)) != 0 {
		t.Fatal(a)
	}
	for _, raw := range []string{blogURL + "/", blogURL + "?", blogURL + "?id=2", "https://notes.example/posts/%73torage", "https://notes.example/posts/one/extra", "https://notes.example/2026/storage/", "https://notes.example.invalid/posts/storage", "https://www.notes.example/posts/storage", "https://unknown.example/posts/storage"} {
		if _, err := Resolve(raw); err == nil {
			t.Errorf("лишний адрес: %s", raw)
		}
	}
}

func TestBlogLayouts(t *testing.T) {
	registerTestBlogs(t)
	for _, tc := range []struct{ name, raw, wrapper string }{
		{"microdata", blogURL, `<article><header><h1>Копии</h1></header><div itemprop="articleBody">BODY</div><footer>noise</footer></article>`},
		{"entry", "https://journal.example/2026/storage/", `<main><article><h1>Копии</h1><div class="entry-content prose">BODY<section class="related-posts">noise</section></div></article></main>`},
		{"ghost", blogURL, `<article><h1>Копии</h1><section class="gh-content">BODY</section><p>noise</p></article>`},
		{"static", blogURL, `<main><header><h1>Копии</h1></header><div class="post-content">BODY</div></main>`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			head := strings.Replace(blogHead, "/posts/storage", tc.raw, 1)
			content := blogText + `<aside>noise</aside><nav>noise</nav><script>noise</script><img src="https://cdn.example/diagram.png" alt="Схема">`
			raw := head + `<nav><h1>noise</h1></nav>` + strings.Replace(tc.wrapper, "BODY", content, 1)
			a := address(t, tc.raw)
			d, err := Extract(t.Context(), a, []byte(raw))
			if err != nil {
				t.Fatal(err)
			}
			if d.Meta.Title != "Копии" || d.Meta.Author != "Автор" || d.Meta.PublishedAt != "2026-03-01T10:00:00Z" {
				t.Fatal(d.Meta)
			}
			md, err := article.Markdown(t.Context(), d.Body)
			if err != nil {
				t.Fatal(err)
			}
			reader, err := article.Reader(d.Body, nil)
			if err != nil || strings.Contains(string(reader), "cdn.example") {
				t.Fatal("внешняя иллюстрация", err)
			}
			for _, out := range []string{string(md), string(reader)} {
				for _, part := range []string{"Первый абзац", "Восстановление", "check --offline", "оставляем в конце", "https://" + a.Adapter + "/guide"} {
					if strings.Count(out, part) != 1 {
						t.Errorf("потеря или дубль %q: %s", part, out)
					}
				}
				if strings.Contains(out, "noise") || strings.Contains(out, "Копии") {
					t.Error(out)
				}
			}
		})
	}
}

func TestBlogRefusals(t *testing.T) {
	registerTestBlogs(t)
	a := address(t, blogURL)
	body := `<div class="entry-content">` + blogText + `</div>`
	post := `<article><h1>Копии</h1>` + body + `</article>`
	for name, raw := range map[string]string{
		"no canonical":       `<meta property="og:url" content="/posts/storage">` + post,
		"wrong canonical":    strings.Replace(blogHead, "storage", "another", 1) + post,
		"wrong og":           blogHead + `<meta property="og:url" content="/posts/another">` + post,
		"login":              blogHead + post + `<form><input type="password"></form>`,
		"paywall":            blogHead + post + `<aside class="paywall">Войдите</aside>`,
		"short":              blogHead + strings.Replace(post, blogText, `<p>Анонс.</p><p>Войдите.</p>`, 1),
		"excerpt":            blogHead + strings.Replace(post, "entry-content", "entry-content excerpt", 1),
		"links":              blogHead + strings.Replace(post, blogText, strings.Repeat(`<p><a href="/">`+strings.Repeat("Навигация ", 20)+`</a></p>`, 2), 1),
		"login without form": blogHead + strings.Replace(post, "entry-content", "entry-content login-required", 1),
		"canonical in body":  strings.Replace(post, blogText, blogHead+blogText, 1),
		"one long paragraph": blogHead + strings.Replace(post, blogText, `<p>`+strings.Repeat("Анонс ", 100)+`</p>`, 1),
		"two articles":       blogHead + post + post,
		"two bodies":         blogHead + strings.Replace(post, body, body+body, 1),
		"no title":           blogHead + `<article>` + body + `</article>`,
		"no container":       blogHead + `<article><h1>Копии</h1>` + blogText + `</article>`,
		"only hidden":        blogHead + strings.Replace(post, blogText, `<div hidden>`+blogText+`</div>`, 1),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := Extract(t.Context(), a, []byte(raw)); err == nil {
				t.Error("принята неподтверждённая или неполная статья")
			}
		})
	}
}
