// Package source identifies supported publications and extracts them without network access.
package source

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/net/html"
)

type ArticleID string

type Address struct{ Adapter, ExternalKey, URL string }

// IsGeneric отличает проверенный общий адрес от адреса специального адаптера.
func (a Address) IsGeneric() bool {
	return a.Adapter != "" && byDomain(a.Adapter).domain == ""
}

// SameArticle сравнивает разрешённые адреса. Только специальные правила допускают разные URL.
func (a Address) SameArticle(other Address) bool {
	return a.Adapter == other.Adapter && a.ExternalKey == other.ExternalKey && (!a.IsGeneric() || a.URL == other.URL)
}

func (a Address) ArticleID() ArticleID {
	sum := sha256.Sum256([]byte(a.Adapter + ":" + a.ExternalKey))
	return ArticleID(hex.EncodeToString(sum[:]))
}

var idPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

func ParseArticleID(s string) (ArticleID, error) {
	if !idPattern.MatchString(s) {
		return "", errors.New("неверный ID статьи")
	}
	return ArticleID(s), nil
}

type Metadata struct {
	Title, Author, PublishedAt, ModifiedAt, Complexity string
	Hubs, Labels                                       []string
}

type Document struct {
	Meta Metadata
	Body *html.Node
}

// ErrUnsupported отличает страницу без адаптера от неверного или неоднозначного адреса.
var ErrUnsupported = errors.New("нет адаптера для этой страницы")

var ErrPaywall = errors.New("доступ к полному тексту ограничен")

type adapter struct {
	domain                   string
	imageHosts               []string
	parse                    func(url.URL) (key, pathAndQuery string)
	topics, publicationTypes func(Metadata) []string
	idAttr                   string
	paywall                  func(*html.Node) bool
	extract                  func(page) (Document, error)
}

var sites []adapter

func init() {
	sites = register(
		adapter{
			domain: "habr.com", imageHosts: []string{"habrastorage.org"},
			parse: parseHabr, idAttr: "data-article-id", extract: extractHabr,
			topics: habrTopics, publicationTypes: labels,
		},
		adapter{
			domain: "business.habr.com", imageHosts: []string{"habrastorage.org"},
			// Номера пересекаются с habr.com, поэтому нужен canonical или og:url.
			parse: parseHabrBusiness, extract: extractHabr,
			topics: habrTopics, publicationTypes: labels,
		},
		adapter{
			domain: "xakep.ru", imageHosts: []string{"xakep.ru", "static.xakep.ru"},
			parse: parseXakep, paywall: xakepPaywall, extract: extractXakep, topics: labels,
		},
		adapter{
			domain: "medium.com", imageHosts: []string{"miro.medium.com", "cdn-images-1.medium.com", "cdn-images-2.medium.com"},
			parse: parseMedium, paywall: mediumPaywall, extract: extractMedium,
		},
		adapter{
			domain: "www.toptal.com", imageHosts: []string{"bs-uploads.toptal.io", "assets.toptal.io"},
			parse: parseToptal, extract: extractToptal,
		},
		adapter{domain: "stackabuse.com", parse: parseStackAbuse, paywall: blogPaywall, extract: extractPublicBlog},
		adapter{domain: "www.atlassian.com", imageHosts: []string{"atlassianblog.wpengine.com"}, parse: parseAtlassian, paywall: blogPaywall, extract: extractPublicBlog},
		adapter{domain: "www.reddit.com", parse: parseReddit, extract: extractReddit},
	)
}

func register(all ...adapter) []adapter {
	seen := make(map[string]bool)
	for _, site := range all {
		if seen[site.domain] {
			panic("повтор домена источника: " + site.domain)
		}
		seen[site.domain] = true
	}
	return all
}

func Domains() []string {
	domains := make([]string, len(sites))
	for i, site := range sites {
		domains[i] = site.domain
	}
	return domains
}

func byDomain(domain string) adapter {
	for _, site := range sites {
		if site.domain == domain {
			return site
		}
	}
	return adapter{}
}

func ImageHosts(adapter string) []string { return slices.Clone(byDomain(adapter).imageHosts) }

func labels(m Metadata) []string { return slices.Clone(m.Labels) }

func Topics(adapter string, meta Metadata) []string {
	if topics := byDomain(adapter).topics; topics != nil {
		return topics(meta)
	}
	return nil
}

func PublicationTypes(adapter string, meta Metadata) []string {
	if types := byDomain(adapter).publicationTypes; types != nil {
		return types(meta)
	}
	return nil
}

const maxURL = 8192

var (
	errURL           = errors.New("неверная HTTPS-ссылка на статью")
	hostPattern      = regexp.MustCompile(`^[a-zA-Z0-9.-]+$`)
	escapedSeparator = regexp.MustCompile(`(?i)%(2f|3f|23)`)
)

func unsafeChar(r rune) bool { return r == '\\' || unicode.IsControl(r) || unicode.IsSpace(r) }

// Parse before resolving references: ResolveReference would silently collapse dot segments.
func articleURL(raw string) (*url.URL, error) {
	if !utf8.ValidString(raw) || utf8.RuneCountInString(raw) > maxURL {
		return nil, errURL
	}
	decoded, err := url.PathUnescape(raw)
	if err != nil || !utf8.ValidString(decoded) || strings.Contains(decoded, "%") || strings.IndexFunc(decoded, unsafeChar) >= 0 {
		return nil, errURL
	}
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.Opaque != "" || u.Host == "" && u.Path == "" || u.Host != "" && !hostPattern.MatchString(u.Host) {
		return nil, errURL
	}
	if strings.Contains(u.Path, "..") || u.Path == "." || strings.Contains(u.Path, "/./") || strings.HasSuffix(u.Path, "/.") || escapedSeparator.MatchString(u.RawPath) {
		return nil, errURL
	}
	u.Host = strings.ToLower(u.Host)
	u.Fragment, u.RawFragment = "", ""
	return u, nil
}

// net/url теряет исходные %XX в некоторых путях со смешанным экранированием и Unicode.
func ambiguousPath(u *url.URL) bool {
	return strings.Contains(u.RawPath, "%") && u.RawPath != u.EscapedPath()
}

// Resolve определяет ключ статьи без сети. Успех не гарантирует извлечения текста.
func Resolve(raw string) (Address, error) {
	u, err := articleURL(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return Address{}, errURL
	}
	var a Address
	for _, site := range sites {
		key, path := site.parse(*u)
		if key == "" {
			continue
		}
		if a.Adapter != "" {
			return Address{}, errors.New("неоднозначный адрес статьи")
		}
		a = Address{Adapter: site.domain, ExternalKey: key, URL: "https://" + u.Host + path}
		if utf8.RuneCountInString(a.URL) > maxURL {
			return Address{}, errURL
		}
	}
	if a.Adapter != "" {
		return a, nil
	}
	// Неподдерживаемые пути и поддомены площадок не получают запасного разбора.
	for _, site := range sites {
		domain := strings.TrimPrefix(site.domain, "www.")
		if u.Host == domain || strings.HasSuffix(u.Host, "."+domain) {
			return Address{}, ErrUnsupported
		}
	}
	if !PublicTarget(u, false) {
		return Address{}, errURL
	}
	if u.Path == "" || u.Path == "/" {
		return Address{}, ErrUnsupported
	}
	normalized := u.String()
	sum := sha256.Sum256([]byte(normalized))
	return Address{Adapter: u.Host, ExternalKey: "url-v1:" + hex.EncodeToString(sum[:]), URL: normalized}, nil
}
