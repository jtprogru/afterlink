package catalog

import (
	"fmt"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

func parse(t *testing.T, raw string) Query {
	t.Helper()
	v, err := url.ParseQuery(raw)
	if err != nil {
		t.Fatal(err)
	}
	q, err := Parse(v)
	if err != nil {
		t.Fatalf("%q: %v", raw, err)
	}
	return q
}

func TestCatalogQuery(t *testing.T) {
	for _, raw := range []string{"q=a%0ab", "page=0", "page=+1", "page=1&page=2", "page=9223372036854775808", "size=3", "status=other", "sort=", "sort=bad", "site=other.test", "year=0000", "year=002", "year=%2B012", "year=２０２０", "year=2020+", "readable=0", "attention=2", "manual_html=", "known=yes", "unavailable=0", "subscription_id=-1", "subscription_id=9223372036854775808", "collection=1"} {
		v, _ := url.ParseQuery(raw)
		if _, err := Parse(v); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
	for _, raw := range []string{"", "site=&year=", "year=0001", "year=9999", "topic=Unknown", "subscription_id=1", "size=500", "size=25", "size=50", "size=100"} {
		parse(t, raw)
	}
}

func TestCatalogLibrary(t *testing.T) {
	rows := []store.LibraryRow{
		{Seq: 4, Adapter: "habr.com", Status: "saved", HTMLID: 1, MDID: 2, Manual: true, Unavailable: true, Metadata: source.Metadata{Title: "  Ёж ", Author: " Анна ", Hubs: []string{" КОД * ", "код", "C*"}, Labels: []string{" Go ", "go"}, Complexity: " Средний ", PublishedAt: "2020-01-01T01:00:00+05:00"}, Subscriptions: []store.LibrarySubscription{{ID: 7}}},
		{Seq: 3, Adapter: "xakep.ru", Status: "html", HTMLID: 3, HasError: true, Metadata: source.Metadata{Title: "ёж", Author: "анна", PublishedAt: "2019-12-31T23:00:00Z"}},
		{Seq: 2, Adapter: "medium.com", Status: "check", HTMLID: 4, MDID: 5, HasError: true, Metadata: source.Metadata{Title: "100%_Straße", Author: "Борис", Labels: []string{"Код"}, PublishedAt: "bad"}},
		{Seq: 1, Adapter: "habr.com", Status: "waiting", Metadata: source.Metadata{Title: " ", Hubs: []string{"Код"}, PublishedAt: "2019-12-31T23:00:00Z"}},
	}
	l := New(rows)
	if g := l.Groups["topic"]; len(g) != 2 || g[0].Name != "КОД" || g[0].Total != 2 || g[0].Readable != 1 || g[1].Name != "C*" {
		t.Fatalf("topics: %+v", g)
	}
	if g := l.Groups["author"]; len(g) != 2 || g[0].Name != "Анна" || g[0].Readable != 2 {
		t.Fatalf("authors: %+v", g)
	}
	if g := l.Groups["year"]; len(g) != 2 || g[0].Name != "2019" || g[1].Name != "2020" {
		t.Fatalf("years: %+v", g)
	}
	if g := l.Groups["label"]; len(g) != 1 || g[0].Total != 1 {
		t.Fatalf("labels: %+v", g)
	}
	for raw, want := range map[string]string{
		"": "4321", "q=100%25_": "2", "q=_": "2", "q=STRASSE": "2", "q=+АННА+": "43", "topic=код": "41", "topic=Ко": "", "label=код": "", "readable=1": "43", "attention=1": "32", "attention=1&status=errors": "32", "status=check": "2", "known=1": "4", "subscription_id=7": "4", "subscription_id=1": "", "manual_html=1&unavailable=1&site=habr.com&label=go&author=АННА&year=2020&complexity=средний": "4", "sort=title": "2431", "sort=published": "3142", "size=10&page=9223372036854775807&status=waiting": "1",
	} {
		p, err := l.Select(parse(t, raw))
		if err != nil {
			t.Fatal(err)
		}
		got := ""
		for _, a := range p.Items {
			got += fmt.Sprint(a.Seq)
		}
		if got != want {
			t.Errorf("%s: %s want %s", raw, got, want)
		}
	}
	p, err := l.Select(parse(t, "q=анна&status=errors"))
	if err != nil || p.Counts["total"] != 2 || p.Counts["saved"] != 1 || p.Counts["errors"] != 1 || p.Total != 1 {
		t.Errorf("counts %+v: %v", p, err)
	}
	if _, err = l.Select(parse(t, "page=9223372036854775807")); err != store.ErrNotFound {
		t.Errorf("out of range %v", err)
	}
}

func TestCatalogOldCalendar(t *testing.T) {
	var rows []store.LibraryRow
	for i, stamp := range []string{"2019-02-28T23:59:59Z", "2019-03-01T00:00:00Z", "2019-02-29T10:00:00Z", "", "2019-02-28T10:00:00+03:00"} {
		rows = append(rows, store.LibraryRow{Seq: int64(i + 1), Status: "waiting", Metadata: source.Metadata{PublishedAt: stamp}})
	}
	now := time.Date(2024, 3, 1, 1, 0, 0, 0, time.FixedZone("test", 3*3600))
	old := New(rows).Older(now, "")
	if len(old) != 2 || old[0].Seq != 1 || old[1].Seq != 5 {
		t.Fatalf("older: %+v", old)
	}
	if len(New(rows).Older(now.Add(-24*time.Hour), "")) != 0 {
		t.Fatal("included exact fifth anniversary")
	}
}

func TestCatalogCollection(t *testing.T) {
	a, b := strings.Repeat("a", 64), strings.Repeat("b", 64)
	for _, raw := range []string{"first=", "collection=", "first=1", "first=" + a + "," + b, "first=" + a + "&first=" + b, "first=" + a + "&collection=" + b, "collection=" + a + "&collection=" + b, "collection=" + a + "," + a, "collection=" + strings.ToUpper(a), "collection=" + a + "," + b + "," + strings.Join([]string{strings.Repeat("c", 64), strings.Repeat("d", 64), strings.Repeat("e", 64), strings.Repeat("f", 64)}, ",")} {
		v, _ := url.ParseQuery(raw)
		if _, err := ParseCollection(v); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
	rows := []store.LibraryRow{{Status: "html", HTMLID: 1}, {Status: "saved", HTMLID: 1}, {Status: "saved", MDID: 2}, {Status: "check", HTMLID: 1, MDID: 2}}
	for n := 0; n <= 6; n++ {
		l := New(rows)
		d, err := ParseCollection(url.Values{"first": {a}})
		if err != nil {
			t.Fatal(err)
		}
		picked := d.Pick(l.Candidates)
		if len(picked) != min(5, n) || len(l.Candidates) != n || n > 0 && string(picked[0].ID) != a {
			t.Fatal(n, picked)
		}
		for i, item := range picked {
			if slices.Contains(picked[:i], item) {
				t.Fatal("duplicate article")
			}
		}
		if n > 0 && (string(l.Suggest(source.ArticleID(a), "").ID) != a || n > 1 && string(l.Suggest("", source.ArticleID(a)).ID) == a) {
			t.Fatal(n, "suggestion")
		}
		rows = append(rows, store.LibraryRow{Status: "saved", ID: source.ArticleID(strings.Repeat(string(rune('a'+n)), 64)), HTMLID: 1, MDID: 2})
	}
	fixed, err := ParseCollection(url.Values{"collection": {b + "," + a}})
	if err != nil {
		t.Fatal(err)
	}
	picked := fixed.Pick(New(rows).Candidates)
	if len(picked) != 2 || string(picked[0].ID) != b {
		t.Fatal(picked)
	}
	rows[5].Status = "check"
	picked = fixed.Pick(New(rows).Candidates)
	if len(picked) != 1 || string(picked[0].ID) != a {
		t.Fatal("substituted an unexpected article")
	}
}
