package source

import (
	"slices"
	"strings"
	"testing"
)

const (
	habrURL   = "https://habr.com/ru/articles/42/"
	mediumURL = "https://medium.com/p/a1b2c3d4e5f6"
	xakepURL  = "https://xakep.ru/2026/12/23/article-name/"
)

func TestArticleID(t *testing.T) {
	for _, tc := range []struct{ raw, normalized, key, id string }{
		{habrURL, habrURL, "42", "a23f9f9bad78e2ac1d59ee8a98e38c532b4811b7a6df73296e6944621bb22a52"},
		{"HTTPS://HABR.COM/en/companies/a_b-4/articles/00042?x=y#z", "https://habr.com/en/companies/a_b-4/articles/42/", "42", "a23f9f9bad78e2ac1d59ee8a98e38c532b4811b7a6df73296e6944621bb22a52"},
		{mediumURL, mediumURL, "a1b2c3d4e5f6", "800d5239dcd764e2785fdb5a1fd1200936e6aa63c78621384eefb3fb820d1e51"},
		{"https://Alice.Medium.com/@writer/Story-A1B2C3D4E5F6/?src=x", "https://alice.medium.com/@writer/Story-a1b2c3d4e5f6", "a1b2c3d4e5f6", "800d5239dcd764e2785fdb5a1fd1200936e6aa63c78621384eefb3fb820d1e51"},
		{"https://Xakep.ru/2026/12/23/Article-Name#top", xakepURL, "2026/12/23/article-name", "27040f7878fdf9d12af066e3c5499ddc5ec301c2b682279c9e7389301a8408e6"},
	} {
		a, err := Resolve(tc.raw)
		if err != nil || a.URL != tc.normalized || a.ExternalKey != tc.key || string(a.ArticleID()) != tc.id {
			t.Errorf("%q: %+v %v %v", tc.raw, a, a.ArticleID(), err)
		}
		if id, err := ParseArticleID(tc.id); err != nil || string(id) != tc.id {
			t.Errorf("%s: %v", tc.id, err)
		}
	}
	valid := strings.Repeat("a", 64)
	for _, s := range []string{"", "42", valid[:63], valid + "0", valid + "\n", valid[:63] + "\x00", strings.ToUpper(valid), valid[:63] + "g"} {
		if _, err := ParseArticleID(s); err == nil {
			t.Errorf("accepted %q", s)
		}
	}
}

func TestResolve(t *testing.T) {
	checkGenericHost(t, "https://habr.com.evil/ru/articles/1/")
	checkGenericHost(t, "https://not-habr.com/ru/articles/1/")
	for raw, key := range map[string]string{
		"https://habr.com/en/articles/9223372036854775807":       "9223372036854775807",
		"https://xakep.ru/2024/02/29/Сеть-1/":                    "2024/02/29/сеть-1",
		"https://medium.com/@автор/Статья-a1b2c3d4e5f6":          "a1b2c3d4e5f6",
		habrURL + "?" + strings.Repeat("a", 8192-len(habrURL)-1): "42",
	} {
		a, err := Resolve(raw)
		if err != nil || a.ExternalKey != key {
			t.Errorf("%s: %+v %v", key, a, err)
		}
		if b, err := Resolve(a.URL); err != nil || b != a {
			t.Errorf("roundtrip %+v: %+v %v", a, b, err)
		}
	}
	for _, raw := range []string{
		"", "http://habr.com/ru/articles/1/", "https://user@habr.com/ru/articles/1/", "https://@habr.com/ru/articles/1/", "https://habr.com:443/ru/articles/1/", "https://habr.com:/ru/articles/1/",
		"https://habr.com/ru/articles/0/", "https://habr.com/ru/articles/9223372036854775808/", "https://habr.com/ru/articles/١/", "https://habr.com/ru/companies/../articles/1/", "https://habr.com/ru/articles%2F42/",
		habrURL + "/", habrURL + "\n", habrURL + "?x=\\", habrURL + "#\t", habrURL + "?x=%ff", habrURL + "?x=%", habrURL + "#%00", habrURL + "#a b", habrURL + "?" + strings.Repeat("a", 8192-len(habrURL)),
		"https://xakep.ru/2023/02/29/story/", "https://xakep.ru/0000/01/01/story", "https://xakep.ru/2026/01/01/" + strings.Repeat("я", 2000),
		"https://alice.b.medium.com/p/a1b2c3d4e5f6", "https://alice-.medium.com/p/a1b2c3d4e5f6", "https://medium.com/@writer", "https://medium.com/../story-a1b2c3d4e5f6", "https://medium.com/%252e%252e/story-a1b2c3d4e5f6", "https://medium.com/p%2fa1b2c3d4e5f6", mediumURL + "/extra",
	} {
		if a, err := Resolve(raw); err == nil {
			t.Errorf("accepted %q as %+v", raw, a)
		}
	}
}

const businessURL = "https://business.habr.com/ru/publications/620/"

func TestResolveHabrBusiness(t *testing.T) {
	want := Address{Adapter: "business.habr.com", ExternalKey: "620", URL: businessURL}
	for _, raw := range []string{businessURL, "https://BUSINESS.habr.com/ru/publications/00620?from=feed#top"} {
		if got := address(t, raw); got != want || got.IsGeneric() || got.ArticleID() == address(t, "https://habr.com/ru/articles/620/").ArticleID() {
			t.Errorf("неверный адрес публикации: %+v", got)
		}
	}
	for _, raw := range []string{
		"https://business.habr.com/ru/publications/", "https://business.habr.com/ru/publications/0/",
		"https://business.habr.com/ru/publications/9223372036854775808/", businessURL + "comments/",
		"https://business.habr.com/en/publications/620/", "https://business.habr.com/ru/articles/620/",
		"https://habr.com/ru/publications/620/", "https://other.business.habr.com/ru/publications/620/",
	} {
		if a, err := Resolve(raw); err == nil {
			t.Errorf("принят %q как %+v", raw, a)
		}
	}
}

func TestResolveToptal(t *testing.T) {
	checkGenericHost(t, "https://www.toptal.com.example.org/developers/ai/example-post")
	const base = "https://www.toptal.com/developers/"
	const path = "android/example-post"
	want := Address{Adapter: "www.toptal.com", ExternalKey: "developers/" + path, URL: base + path}
	for _, raw := range []string{base + path, base + path + "/?utm_source=feed#topic"} {
		if got, err := Resolve(raw); err != nil || got != want {
			t.Errorf("адрес статьи: %+v, %v", got, err)
		}
	}
	for _, raw := range []string{base + "blog", base + "blog.rss", base + "blog/back-end", base + "resume/someone", base + "android", base + "android/interview-questions", base + "android/hiring-guide", base + path + "/more", base + "android/../post", base + "android/a%2Fb", base + "java/x.html", base + "java/" + strings.Repeat("a", 3000), "https://www.toptal.com/designers/ui/example-post"} {
		if _, err := Resolve(raw); err == nil {
			t.Errorf("не статья: %s", raw)
		}
	}
}

func TestResolveImageHosts(t *testing.T) {
	expected := map[string][]string{
		"habr.com":          {"habrastorage.org"},
		"business.habr.com": {"habrastorage.org"},
		"xakep.ru":          {"xakep.ru", "static.xakep.ru"},
		"www.toptal.com":    {"bs-uploads.toptal.io", "assets.toptal.io"},
		"stackabuse.com":    {},
		"www.atlassian.com": {"atlassianblog.wpengine.com"},
		"www.reddit.com":    {},
		"medium.com":        {"miro.medium.com", "cdn-images-1.medium.com", "cdn-images-2.medium.com"},
	}
	if len(Domains()) != len(expected) || len(ImageHosts("alien.example")) != 0 {
		t.Fatal(Domains())
	}
	for _, domain := range Domains() {
		if !slices.Equal(expected[domain], ImageHosts(domain)) {
			t.Errorf("%s: %v", domain, ImageHosts(domain))
		}
	}
}
