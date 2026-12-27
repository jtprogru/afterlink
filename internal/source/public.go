package source

import (
	"net/url"
	"regexp"
	"strings"
)

var hostLabel = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)

// PublicHost проверяет синтаксис нормализованного имени. DNS и адрес соединения проверяет httpclient.
func PublicHost(host string) bool {
	if len(host) > 253 || !strings.Contains(host, ".") {
		return false
	}
	for label := range strings.SplitSeq(host, ".") {
		if !hostLabel.MatchString(label) {
			return false
		}
	}
	tld := host[strings.LastIndexByte(host, '.')+1:]
	switch tld {
	case "localhost", "localdomain", "local", "internal", "intranet", "lan", "home", "arpa", "onion", "invalid":
		return false
	}
	return tld[0] >= 'a' && tld[0] <= 'z'
}

// PublicTarget проверяет хост, путь и параметры после проверки исходной HTTPS-ссылки.
// Персональные параметры допустимы только при запросе самой ленты.
func PublicTarget(u *url.URL, feed bool) bool {
	if !PublicHost(u.Host) || strings.Contains(u.Path, "//") || ambiguousPath(u) || len(u.String()) > maxURL {
		return false
	}
	for segment := range strings.SplitSeq(u.Path, "/") {
		if segment == "." || segment == ".." {
			return false
		}
	}
	query, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return false
	}
	for key := range query {
		switch strings.ToLower(key) {
		case "password":
			return false
		case "access_token", "private_token", "auth_token", "oauth_token", "token", "auth", "authorization", "bearer", "key", "api_key", "apikey", "api-key", "secret", "signature", "sig", "x-amz-signature", "x-goog-signature":
			if !feed {
				return false
			}
		}
	}
	return true
}
