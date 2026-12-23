package article

import (
	"bytes"
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"golang.org/x/net/html"
)

func markdownDOM(t testing.TB, src string) *html.Node {
	t.Helper()
	doc, err := html.Parse(strings.NewReader(src))
	if err != nil {
		t.Fatal(err)
	}
	for n := range doc.Descendants() {
		if n.Type == html.ElementNode && n.Data == "body" {
			return n
		}
	}
	t.Fatal("missing body")
	return nil
}

func TestMarkdownContract(t *testing.T) {
	t.Setenv("AFTERLINK_DEFAULT_COMPLEXITY", "")
	// Sanitized fragments corresponding to 86cb009 test_processing, test_sources and test_reader.
	for _, tt := range []struct {
		name, title, url, complexity string
		labels                       []string
	}{
		{"habr", "Проверка", "https://habr.com/ru/articles/42/", "Средний", []string{"Кейс", "Перевод"}},
		{"company", "B", "https://habr.com/en/companies/acme/articles/42/", "", nil},
		{"xakep", "Example", "https://xakep.ru/2026/12/14/ai-games/", "", nil},
		{"medium", "Example", "https://medium.com/p/9f9e6005e9ed", "", nil},
		{"reader", "Заголовок", "https://habr.com/ru/articles/17/", "", nil},
		{"structure", "[Title]\n<tag>", "https://example.test/", "*easy*", []string{"label\none", "[two]"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			src, err := os.ReadFile("testdata/" + tt.name + ".html")
			if err != nil {
				t.Fatal(err)
			}
			want, err := os.ReadFile("testdata/" + tt.name + ".md")
			if err != nil {
				t.Fatal(err)
			}
			body := markdownDOM(t, string(src))
			got, err := MarkdownDocument(t.Context(), body, tt.title, tt.url, tt.complexity, tt.labels)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, want) {
				t.Errorf("got:\n%s\nwant:\n%s", got, want)
			}
			_, content, ok := bytes.Cut(want, []byte(HeaderBoundary))
			again, err := Markdown(t.Context(), body)
			if err != nil || !ok || !bytes.Equal(again, content) {
				t.Errorf("body after rebuild: %s (%v)", again, err)
			}
		})
	}
	// conftest.library A–F: B and F have no local HTML; never publish metadata alone.
	for _, tt := range []struct{ name, src, want string }{
		{"A", "<p>Local Alpha</p>", "Local Alpha\n"}, {"B", "", ""},
		{"C", `<div class="entry__content"><p>Local Gamma</p></div>`, "Local Gamma\n"},
		{"D", "<section><p>Local Delta</p></section>", "Local Delta\n"},
		{"E", "<p>Local Echo</p>", "Local Echo\n"}, {"F", "", ""},
		{"unsafe", `<p onclick="alert()"><a href="javascript:alert(1)">unsafe</a> <img src="data:image/png,x" alt="[alt]"></p><script>noise</script><svg>bad</svg><p>&lt;script&gt; ![x](javascript:bad)</p>`, "unsafe \\[alt\\]\n\n&lt;script&gt; !\\[x\\](javascript:bad)\n"},
		{"hidden", `<div hidden>noise</div><template>noise</template><nav>menu</nav>`, ""},
		{"lists", `<ul><li><p>one</p><p>two</p></li><li>three</li></ul>`, "- one\n\n  two\n- three\n"},
		{"no header", `<table><tr><td>data</td></tr></table>`, "|  |\n| --- |\n| data |\n"},
		{"span across empty row", `<table><tr><td rowspan="2">A</td></tr><tr></tr><tr><td>B</td></tr></table>`, "|  |\n| --- |\n| A |\n|  |\n| B |\n"},
		{"boundary", `<p>before</p><hr><p>after</p>`, "before\n\n---\n\nafter\n"},
		{"whitespace", `<p> a<b> b </b>c</p><p> 1. not a list</p>`, "a **b** c\n\n1\\. not a list\n"},
		{"empty markers", `<br><hr><pre> </pre><ul><li> </li></ul>`, ""},
		{"code escapes", "<pre><code class='language-foo`'>&lt;text&gt;\n```\nend</code></pre>", "````\n<text>\n```\nend\n````\n"},
		{"link protocols", `<a href="mailto:team@example.test">mail</a> <a href="https://example.test/a?x=1&amp;y=2">docs</a> <a href="http://[">broken</a>`, "[mail](mailto:team@example.test) [docs](https://example.test/a?x=1&amp;y=2) broken\n"},
		{"adjacent code", "<code>x</code><code>`&lt;img&gt;</code>", "`x` `` `<img> ``\n"},
		{"literal punctuation", `!<a href="https://example.test/">not an image</a>`, "\\![not an image](https://example.test/)\n"},
		{"quote code", "<blockquote><pre>  code\n\n  end</pre></blockquote>", "> ```\n>   code\n>\n>   end\n> ```\n"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Markdown(t.Context(), markdownDOM(t, tt.src))
			if (err != nil) != (tt.want == "") || string(got) != tt.want {
				t.Errorf("got %q (%v), want %q", got, err, tt.want)
			}
		})
	}
}

func TestMarkdownDocumentFragment(t *testing.T) {
	body := markdownDOM(t, `<blockquote><p><a href="#note%20one(a)">Note</a></p></blockquote>`)
	got, err := MarkdownDocument(t.Context(), body, "Example", "https://example.test/article?q=1&x=2#old", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	_, content, ok := bytes.Cut(got, []byte(HeaderBoundary))
	if !ok || string(content) != "> [Note](https://example.test/article?q=1&amp;x=2#note%20one%28a%29)\n" {
		t.Fatalf("fragment link: %s", got)
	}
}

func TestMarkdownTableSpans(t *testing.T) {
	body := markdownDOM(t, `<table>
		<thead><tr><th>Left</th><th colspan="2">Center</th><th>Right</th></tr></thead>
		<tbody>
		<tr><td>A</td><td rowspan="2" colspan="2">B</td><td>C</td></tr>
		<tr><td>D</td><td>E</td></tr>
		<tr><td rowspan="0">F</td><td colspan="2">G</td><td>H</td></tr>
		<tr><td>I</td><td>J</td><td>K</td></tr>
		</tbody>
		<tbody><tr><td>L</td><td>M</td><td>N</td><td>O</td></tr></tbody>
	</table>`)
	const want = `| Left | Center |  | Right |
| --- | --- | --- | --- |
| A | B |  | C |
| D |  |  | E |
| F | G |  | H |
|  | I | J | K |
| L | M | N | O |
`
	if got, err := Markdown(t.Context(), body); err != nil || string(got) != want {
		t.Fatalf("table spans: %s (%v)", got, err)
	}
}

func TestMarkdownTableExpansionLimit(t *testing.T) {
	row := `<tr><td colspan="99999999999999999999999999">value</td></tr>`
	one := markdownDOM(t, "<table>"+row+"</table>")
	if got, err := Markdown(t.Context(), one); err != nil || bytes.Count(got, []byte(" --- |")) != 1000 {
		t.Fatalf("HTML span limit: %d bytes (%v)", len(got), err)
	}
	body := markdownDOM(t, "<table>"+strings.Repeat(row, 12000)+"</table>")
	if got, err := Markdown(t.Context(), body); !errors.Is(err, errMarkdownLimit) || got != nil {
		t.Fatalf("expanded table: %d bytes (%v)", len(got), err)
	}
}

func TestMarkdownLimits(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if got, err := Markdown(ctx, markdownDOM(t, "<p>body</p>")); !errors.Is(err, context.Canceled) || got != nil {
		t.Fatalf("cancel: %q, %v", got, err)
	}
	for name, n := range map[string]*html.Node{
		"nil":    nil,
		"utf8":   {Type: html.TextNode, Data: "\xff"},
		"depth":  markdownDOM(t, strings.Repeat("<div>", 400)+"text"),
		"nodes":  markdownDOM(t, strings.Repeat("<br>", 200001)+"text"),
		"output": {Type: html.TextNode, Data: strings.Repeat("&", 10<<20)},
	} {
		if got, err := Markdown(t.Context(), n); err == nil || got != nil {
			t.Fatalf("%s: expected error; got %d bytes", name, len(got))
		}
	}
	body := markdownDOM(t, "<p>First paragraph</p>"+strings.Repeat(" ", (20<<20)-22))
	if got, err := Markdown(t.Context(), body); err != nil || string(got) != "First paragraph\n" {
		t.Fatalf("padded article: %d bytes (%v)", len(got), err)
	}
	if got, err := MarkdownDocument(t.Context(), markdownDOM(t, "<p> </p>"), "Empty", "https://example.test/", "", nil); err == nil || got != nil {
		t.Fatal("published header without body")
	}
	for _, url := range []string{"javascript:alert(1)", "https://example.org/\n# bad"} {
		if got, err := MarkdownDocument(t.Context(), body, "Example", url, "", nil); err == nil || got != nil {
			t.Fatalf("unsafe header: %q (%v)", got, err)
		}
	}
}

func BenchmarkMarkdownLimit(b *testing.B) {
	for _, tt := range []struct{ name, pattern string }{{"plain", "a"}, {"escaped", "a*"}} {
		b.Run(tt.name, func(b *testing.B) {
			body := markdownDOM(b, "<p>"+strings.Repeat(tt.pattern, ((20<<20)-7)/len(tt.pattern))+"</p>")
			b.ReportAllocs()
			for b.Loop() {
				if _, err := Markdown(b.Context(), body); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
