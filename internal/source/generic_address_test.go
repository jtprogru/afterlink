package source

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func checkGenericHost(t *testing.T, raw string) {
	t.Helper()
	a := address(t, raw)
	host, _, _ := strings.Cut(strings.TrimPrefix(raw, "https://"), "/")
	if !a.IsGeneric() || a.Adapter != host || a.URL != raw || a.ExternalKey != fmt.Sprintf("url-v1:%x", sha256.Sum256([]byte(raw))) || len(ImageHosts(a.Adapter)) != 0 {
		t.Fatal("чужой хост получил права площадки или другой ключ", a)
	}
}

func TestGenericAddress(t *testing.T) {
	before := Domains()
	seen := map[ArticleID]bool{}
	for _, suffix := range []string{"/P", "/p", "/P/", "/P?b=1&a=2", "/P?a=2&b=1", "/P?a=2&a=2&b=1", "/P?x=a%2Fb", "/P?x=a%2fb", "/%50", "/" + strings.Repeat("q", 8000)} {
		raw := "https://notes.example" + suffix
		a := address(t, "https://NOTES.example"+suffix+"#backup")
		expected := Address{Adapter: "notes.example", URL: raw, ExternalKey: fmt.Sprintf("url-v1:%x", sha256.Sum256([]byte(raw)))}
		if !a.IsGeneric() || a != expected || address(t, raw) != a || seen[a.ArticleID()] || len(ImageHosts(a.Adapter)) != 0 {
			t.Fatalf("неверный или повторный ключ: %+v", a)
		}
		seen[a.ArticleID()] = true
	}
	if len(before) != len(Domains()) {
		t.Fatal(Domains())
	}
	for _, host := range []string{"habr.com", "www.habr.com", "alice.medium.com", "www.reddit.com", "reddit.com", "old.reddit.com", "toptal.com", "atlassian.com", "m.xakep.ru"} {
		if _, err := Resolve("https://" + host + "/profile"); !errors.Is(err, ErrUnsupported) {
			t.Error(host, err)
		}
	}
	for _, raw := range []string{"https://localhost/p", "https://127.0.0.1/p", "https://notes.local/p", "https://p.example:443/a", "https://a@notes.example/a", "https://notes.example/a//b", "https://notes.example/тема/%41", blogURL + "?access_%74oken=secret", blogURL + "?api-key=x", blogURL + "?Password=x", blogURL + "?x=1;y=2"} {
		if _, err := Resolve(raw); err == nil {
			t.Errorf("принят %q", raw)
		}
	}
	for _, raw := range []string{"https://notes.example", "https://notes.example/", "https://notes.example/?x=1"} {
		if _, err := Resolve(raw); !errors.Is(err, ErrUnsupported) {
			t.Error(raw, err)
		}
	}
}
