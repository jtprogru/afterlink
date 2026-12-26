package feeds

import (
	"strings"
	"testing"
)

const rssHead = `<?xml version="1.0" encoding="UTF-8"?><rss version="2.0"><channel>`
const rssTail = `</channel></rss>`
const atomHead = `<feed xmlns="http://www.w3.org/2005/Atom">`

func TestDecodeRSS2(t *testing.T) {
	issue, err := Decode([]byte(rssHead + `<item xmlns:c="http://purl.org/dc/elements/1.1/"><title>&lt;a&gt; &amp; Лента</title><link>/ru/a</link><guid>http://localhost</guid><author>B</author><c:creator>A</c:creator><pubDate>Sat, 02 Jan 2021 12:00:00 +0300</pubDate><description>secret</description></item><item><guid>X</guid></item><item><link>/b</link><pubDate>Sat, 02 Jan 2021 12:00:00 XYZ</pubDate></item>` + rssTail))
	if err != nil || issue.Format != "RSS" || len(issue.Items) != 2 || issue.Invalid != 1 {
		t.Fatal(issue, err)
	}
	i := issue.Items[0]
	if i.Title != "<a> & Лента" || i.Link != "/ru/a" || i.Key != "http://localhost" || i.Author != "A" || i.PublishedAt != "2021-01-02T12:00:00+03:00" || issue.Items[1].PublishedAt != "" {
		t.Fatal(issue)
	}
}

func TestDecodeAtom(t *testing.T) {
	issue, err := Decode([]byte(atomHead + `<entry><link rel="self" href="/self"/><link href="/html" type="text/html"/><id>1</id><author><name>Автор</name></author><updated>2024-01-02T10:00:00Z</updated></entry><entry><link href="/a"/><link href="/b"/></entry><entry xml:base="https://foo.example/"><link href="/b"/></entry></feed>`))
	if err != nil || len(issue.Items) != 1 || issue.Invalid != 2 || issue.Items[0].Link != "/html" || issue.Items[0].Author != "Автор" || issue.Items[0].PublishedAt != "" {
		t.Fatal(issue, err)
	}
}

func TestDecodeBoundaries(t *testing.T) {
	for _, s := range []string{
		`<feed/>`,
		`<rss version="2.0"/>`,
		`<rss version="2.0"><channel><item/></channel></rss>`,
		atomHead + `</feed><x/>`,
		`<!DOCTYPE rss>` + rssHead + rssTail,
		rssHead + `<item><link>/a</link></item><a>` + rssTail,
		rssHead + `<?pi hello?>` + rssTail,
		rssHead + `&unknown;` + rssTail,
		`<feed xmlns="http://www.w3.org/2005/Atom" xml:base="/"><entry><link href="/relative"/></entry></feed>`,
		rssHead + strings.Repeat(`<a>`, 63) + strings.Repeat(`</a>`, 63) + rssTail,
		rssHead + strings.Repeat(`<item><link>/x</link></item>`, 1001) + rssTail,
		rssHead + strings.Repeat(`<a/>`, 99999) + rssTail,
		rssHead + `<item><link>/a</link><title>` + strings.Repeat("a", 4097) + `</title></item>` + rssTail,
		rssHead + `<item><link>` + strings.Repeat("a", 8193) + `</link></item>` + rssTail,
		rssHead + `<item><guid>` + strings.Repeat("a", 2049) + `</guid><link>/a</link></item>` + rssTail,
		rssHead + `<item><author>` + strings.Repeat("a", 1025) + `</author><link>/a</link></item>` + rssTail,
		strings.Repeat(" ", 5<<20+1),
	} {
		if _, err := Decode([]byte(s)); err == nil {
			t.Errorf("accepted %.90s", s)
		}
	}
	for _, s := range []string{
		atomHead + `</feed>`,
		`<feed xmlns="http://www.w3.org/2005/Atom" xml:base="/"/>`,
		rssHead + rssTail,
		rssHead + strings.Repeat(" ", (5<<20)-len(rssHead+rssTail)) + rssTail,
	} {
		if _, err := Decode([]byte(s)); err != nil {
			t.Error(err)
		}
	}
}

func FuzzDecodeFeed(f *testing.F) {
	f.Add([]byte(rssHead + rssTail))
	f.Add([]byte(atomHead + `<entry><link href="/a"/></entry></feed>`))
	f.Fuzz(func(t *testing.T, b []byte) {
		if len(b) <= 5<<20 {
			_, _ = Decode(b)
		}
	})
}

func TestDecodeMalformedFields(t *testing.T) {
	for _, s := range []string{
		`<?xml malicious?>` + atomHead + `</feed>`,
		atomHead + `<entry><link href="a" href="b"/></entry></feed>`,
		rssHead + `<item><link>/a</link><author>` + strings.Repeat("a", 1025) + `</author></item>` + rssTail,
		atomHead + `<entry><link href="` + strings.Repeat("a", 8193) + `"/></entry></feed>`,
		rssHead + `<item><link>/a</link><extra ` + strings.Repeat(`a="b" `, 65) + `/></item>` + rssTail,
	} {
		if _, err := Decode([]byte(s)); err == nil {
			t.Errorf("accepted %.90s", s)
		}
	}
}

func TestRSSDateWithoutWeekday(t *testing.T) {
	issue, err := Decode([]byte(rssHead + `<item><link>/a</link><pubDate>2 Jan 2006 15:04:05 GMT</pubDate></item>` + rssTail))
	if err != nil || len(issue.Items) != 1 || issue.Items[0].PublishedAt != "2006-01-02T15:04:05Z" {
		t.Fatal(issue, err)
	}
}
