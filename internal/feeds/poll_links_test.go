package feeds

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/jtprogru/afterlink/internal/httpclient"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

func TestFeedHostOnlyLink(t *testing.T) {
	s, f := sectionFeed()
	s.lease.Scopes = []store.FeedScope{{ID: 7, Host: "blog.example", PathPrefix: "/"}}
	f.body = rss("https://blog.example?ref=one#part")
	i := f.poll(t)
	if len(i.Candidates) != 1 || i.Candidates[0].Identity != "url:https://blog.example?ref=one" || !slices.Equal(i.Candidates[0].Matches, s.lease.Scopes) {
		t.Fatal("потерян URL без пути", i)
	}
}

func TestFeedLinkEligibility(t *testing.T) {
	_, f := sectionFeed()
	const hub = "https://habr.com/ru/hubs/devops/?ref="
	f.body = rss(hub+"a#x", hub+"a#y", hub+"b", hub+"x%2520", hub+"a&amp;token=private", habr+"42/")
	i := f.poll(t)
	if i.Unsupported != 3 || i.Invalid != 2 || len(i.Candidates) != 4 {
		t.Fatal(i)
	}
	for n, url := range []string{hub + "a", hub + "a", hub + "b"} {
		c := i.Candidates[n]
		if c.Identity != "url:"+url || c.URL != url || c.Address != (source.Address{}) || c.ValidateIdentity() != nil {
			t.Fatal("ссылка без адаптера стала статьёй или потеряла параметры", c)
		}
	}
	if c := i.Candidates[3]; c.Identity != "article:habr.com:42" || c.Address.URL != habr+"42/" {
		t.Fatal(c)
	}
}

func TestFeedOnlyRelativeXMLBase(t *testing.T) {
	s, f := sectionFeed()
	s.lease.Scopes[0].Priming = true
	f.body = atomHead + `<entry xml:base="https://other.example/"><link href="/ru/rejected"/></entry></feed>`
	var out strings.Builder
	err := PollDue(t.Context(), s, f.client(), &out)
	s.checkCalls(t, "due claim reserve GET fail")
	if !errors.Is(err, ErrPollFailed) || !strings.Contains(out.String(), "неподдерживаемая база") || s.failure != errBase.Error() || s.blocked {
		t.Fatal(out.String(), err)
	}
}

func TestFeedXMLBase(t *testing.T) {
	for name, body := range map[string]string{
		"Atom": `<feed xmlns="http://www.w3.org/2005/Atom" xml:base="https://else.example/"><entry><link href="/ru/rejected"/></entry><entry><link href="` + habr + `42/"/></entry></feed>`,
		"RSS":  rssHead + `<item><link xml:base="/other/">/ru/rejected</link></item><item><title xml:base="/other/">ok</title><link>/ru/articles/42/</link></item>` + rssTail,
	} {
		t.Run(name, func(t *testing.T) {
			s, f := sectionFeed()
			const raw = "https://habr.com/rss"
			s.lease.URL, s.lease.Host, s.lease.URLDigest = raw, "habr.com", Digest(raw)
			f.body = body
			i := f.poll(t)
			if i.Format != name || i.UnsupportedBase != 1 || len(i.Candidates) != 1 || i.Candidates[0].Identity != "article:habr.com:42" {
				t.Fatal(i)
			}
		})
	}
}

func TestFeedBoundary(t *testing.T) {
	base, err := httpclient.ValidateURL("https://blog.example/team/atom")
	must(t, err)
	for _, raw := range []string{"x", "?ref=x", "//else.example/x", "/team/atom#self", "../outside", "a%2fb", "я%2fb", "/тема/%41", "a%252fb", "./a", "//user@blog.example/team/a", "https://blog.example:443/a", "#x", "http://example.org/a", "a%5cb", "a%0db", "a\\b", "hello world", "https://blog.example/../x", "https://blog.example/%2E%2e/x"} {
		if u, err := resolveLink(base, raw); err == nil {
			t.Errorf("unsafe ref %q: %v", raw, u)
		}
	}
	scope := store.FeedScope{Host: "blog.example", PathPrefix: "/team/"}
	for _, raw := range []string{"/team-two/x", "/Team/a", "https://www.blog.example/team/x"} {
		u, err := resolveLink(base, raw)
		must(t, err)
		if matches(scope, u) {
			t.Error(raw)
		}
	}
	u, err := resolveLink(base, "/team/x?q=a%2Fb#one")
	must(t, err)
	if u.String() != "https://blog.example/team/x?q=a%2Fb" || !matches(scope, u) {
		t.Fatal(u)
	}
}

func TestAtomOriginsAndNoBackfill(t *testing.T) {
	s, f := sectionFeed()
	s.lease.Scopes = append(s.lease.Scopes,
		store.FeedScope{ID: 8, Host: "habr.com", PathPrefix: "/ru/companies/company/", EnabledAt: f.now},
		store.FeedScope{ID: 9, Host: "blog.example", PathPrefix: "/team/", EnabledAt: f.now, Priming: true})
	f.body = atomHead + `<entry><link href="https://blog.example/team/0"/><id>z</id></entry></feed>`
	first := f.poll(t)
	if len(first.Candidates) != 1 || first.Candidates[0].Key != "id:z" || !slices.Equal(first.Candidates[0].Matches, s.lease.Scopes[2:]) {
		t.Fatal("неверная граница", first)
	}
	s.lease.Scopes[2].Priming = false
	f.now += s.lease.Interval
	f.body = atomHead + `<entry><id>new-z</id><link href="https://blog.example/team/0"/></entry>
 <entry><link href="https://habr.com/ru/companies/company/articles/42/"/><title>Пример</title></entry>
 <entry><id>old</id><link href="https://blog.example/team/old"/><published>1969-01-01T00:00:00Z</published></entry>
 <entry><link href="https://blog.example/team/?x=1"/><title>Пример</title></entry>
 <entry><link href="https://blog.example/team/?x=2"/><title>Пример</title></entry></feed>`
	c := f.poll(t).Candidates
	if len(c) != 5 || c[0].Key != "id:new-z" || c[0].Identity != first.Candidates[0].Identity || c[1].Identity != "article:habr.com:42" || !slices.Equal(c[1].Matches, s.lease.Scopes[:2]) {
		t.Fatal("смена ключа или перекрытие разделов", c)
	}
	if c[2].Meta.PublishedAt != "1969-01-01T00:00:00Z" || !slices.Equal(c[2].Matches, s.lease.Scopes[2:]) || c[3].Identity == c[4].Identity || !c[3].Address.IsGeneric() || !c[4].Address.IsGeneric() {
		t.Fatal("для отбора хранилищу нужны дата, граница и разные ключи общего адреса", c)
	}
}

func TestOldDuplicateEligibilityIndependentOfOrder(t *testing.T) {
	undated := `<item><link>` + habr + `42/?query=1</link><guid>new</guid></item>`
	old := `<item><link>` + habr + `42/</link><guid>earlier</guid><pubDate>Wed, 31 Dec 1969 00:00:00 +0000</pubDate></item>`
	for n, body := range []string{undated + old, old + undated} {
		_, f := sectionFeed()
		f.body = rssHead + body + rssTail
		c := f.poll(t).Candidates
		if len(c) != 2 || c[n].Key != "guid:new" || c[1-n].Key != "guid:earlier" || c[n].Identity != c[1-n].Identity || c[n].Meta.PublishedAt != "" || c[1-n].Meta.PublishedAt != "1969-12-31T00:00:00Z" {
			t.Fatal("до записи должны дойти оба псевдонима и дата", c)
		}
	}
}
