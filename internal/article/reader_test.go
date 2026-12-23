package article

import (
	"maps"
	"strings"
	"testing"

	"golang.org/x/net/html"
)

func readerDocument(t *testing.T, raw string) *html.Node {
	t.Helper()
	doc, err := html.Parse(strings.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	return doc
}

// Check the DOM after parsing the rendered fragment, not just its serialization.
func readerDOM(t *testing.T, raw string, assets map[string]string) map[string][]*html.Node {
	t.Helper()
	fragment, err := Reader(readerDocument(t, raw), assets)
	if err != nil {
		t.Fatal(err)
	}
	doc := readerDocument(t, `<main><h1>Статья</h1><div class="prose">`+string(fragment)+`</div></main>`)
	tags := make(map[string][]*html.Node)
	for n := range doc.Descendants() {
		if n.Type == html.ElementNode {
			tags[n.Data] = append(tags[n.Data], n)
		}
	}
	return tags
}

func readerAttrs(t *testing.T, n *html.Node, want map[string]string) {
	t.Helper()
	got := make(map[string]string)
	for _, a := range n.Attr {
		got[a.Key] = a.Val
	}
	if len(n.Attr) != len(want) || !maps.Equal(got, want) {
		t.Errorf("%s: attributes %v, want %v", n.Data, n.Attr, want)
	}
}

func TestReaderRejectsActiveContent(t *testing.T) {
	tags := readerDOM(t, `<base href="https://outside.test/"><link rel=prefetch href="/track">
		<meta http-equiv=refresh content="0;url=https://outside.test/">
		<script>BAD</script><style>BAD</style><iframe srcdoc="BAD">BAD</iframe>
		<svg><foreignObject><p>BAD</p></foreignObject></svg><math><mi>BAD</mi></math>
		<object data="/track">BAD</object><template><p>BAD</p></template>
		<form><input autofocus><button>BAD</button></form><embed src="/track">
		<video poster="/track"><source src="/track"></video><!-- BAD -->
		<section><p style="background:url(/track)" data-live="1" onclick="BAD" tabindex="1">
		&lt;img src=x onerror=BAD&gt;</p></section>
		<a href="java&#x09;script:BAD" ping="/track">текст</a>
		<a href="javascri&#112;t:BAD">1</a><a href="data:text/html,BAD">2</a>
		<a href="//outside.test/">3</a><a href="/actions">4</a><a href="file:///BAD">5</a>`, nil)
	for tag, nodes := range tags {
		switch tag {
		case "html", "head", "body", "main", "h1", "div":
		case "p", "a":
			for _, n := range nodes {
				readerAttrs(t, n, nil)
			}
		default:
			t.Errorf("unexpected element %s", tag)
		}
	}
	if len(tags["p"]) != 1 || strings.TrimSpace(tags["p"][0].FirstChild.Data) != "<img src=x onerror=BAD>" ||
		len(tags["a"]) != 6 || tags["a"][0].FirstChild.Data != "текст" {
		t.Fatal("lost text or retained forbidden descendants")
	}
	for n := range tags["main"][0].Descendants() {
		if n.Type == html.CommentNode || n.Type == html.TextNode && strings.TrimSpace(n.Data) == "BAD" {
			t.Errorf("retained %q", n.Data)
		}
	}
}

func TestReaderAccessibility(t *testing.T) {
	tags := readerDOM(t, `<a href="#intro" target="_blank">К разделу</a><h1 id="intro">Раздел</h1>
		<h3>Пример</h3><pre tabindex="-1"><code>if x &lt; y</code></pre>
		<table tabindex="7"><caption>Таблица</caption><thead><tr><th scope="col" colspan="2">Тема</th></tr></thead>
		<tbody><tr><td rowspan="2">Текст</td></tr></tbody></table>
		<details><summary>Подробнее</summary><ol start="3"><li>Три</li></ol></details>
		<a href="https://example.test/a?b=1&amp;c=2" title="&quot; onclick=BAD" ping="/track" target="_self">Сайт</a>
		<a href="http://example.test/">HTTP</a><a href="mailto:a@example.test">Почта</a>`, nil)
	for _, tag := range strings.Fields("h1 h2 h3 pre code table caption thead tbody th td details summary ol li") {
		if len(tags[tag]) != 1 {
			t.Fatalf("expected one %s", tag)
		}
	}
	readerAttrs(t, tags["h2"][0], map[string]string{"id": "section-intro"})
	readerAttrs(t, tags["pre"][0], map[string]string{"tabindex": "0"})
	readerAttrs(t, tags["table"][0], map[string]string{"tabindex": "0"})
	readerAttrs(t, tags["th"][0], map[string]string{"scope": "col", "colspan": "2"})
	readerAttrs(t, tags["td"][0], map[string]string{"rowspan": "2"})
	readerAttrs(t, tags["ol"][0], map[string]string{"start": "3"})
	readerAttrs(t, tags["a"][0], map[string]string{"href": "#section-intro"})
	for i, href := range []string{"https://example.test/a?b=1&c=2", "http://example.test/", "mailto:a@example.test"} {
		want := map[string]string{"href": href, "target": "_blank", "rel": "noopener noreferrer"}
		if i == 0 {
			want["title"] = `" onclick=BAD`
		}
		readerAttrs(t, tags["a"][i+1], want)
	}
}

func TestReaderImages(t *testing.T) {
	const local = "/articles/abc/snapshots/17/assets/123.456"
	tags := readerDOM(t, `<img src="https://outside.test/absent" alt="&lt;script&gt;">
		<figure><img src="https://example.test/a" alt=" Схема " onerror="BAD" loading="lazy" srcset="https://outside.test/a"><figcaption>Подпись</figcaption></figure>
		<img src="https://example.test/a" loading="eager"><img src="https://example.test/b">
		<img src="https://example.test/c"><img src="https://example.test/d"><img src="https://example.test/e">`, map[string]string{
		"https://example.test/a": local,
		"https://example.test/b": "//outside.test/b",
		"https://example.test/c": `/\outside.test/c`,
		"https://example.test/d": "https://outside.test/d",
		"https://example.test/e": "/assets/../actions",
	})
	if len(tags["img"]) != 2 || len(tags["span"]) != 5 || len(tags["script"]) != 0 || len(tags["figcaption"]) != 1 {
		t.Fatalf("unexpected image DOM: %v", tags)
	}
	readerAttrs(t, tags["img"][0], map[string]string{"src": local, "alt": "Схема"})
	readerAttrs(t, tags["img"][1], map[string]string{"src": local, "alt": "", "loading": "lazy"})
	readerAttrs(t, tags["span"][0], map[string]string{"class": "missing-image"})
	if tags["span"][0].FirstChild.Data != "[ <script> ]" || tags["span"][1].FirstChild.Data != "[ Изображение недоступно локально ]" {
		t.Fatal("missing alt or fallback")
	}
}
