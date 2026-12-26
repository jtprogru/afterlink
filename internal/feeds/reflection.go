package feeds

import (
	"net/url"
	"regexp"
	"strings"

	"github.com/jtprogru/afterlink/internal/httpclient"
	"github.com/jtprogru/afterlink/internal/source"
)

type feedMarkers []string

const markerMinBytes = 8

// Помимо адреса ищем значения авторизации любой длины и прочие значения
// и сегменты от 8 байт. Возможны совпадения с обычными словами издателя.
func markersFor(base *url.URL) feedMarkers {
	raw := base.String()
	markers := feedMarkers{raw}
	if decoded, err := url.PathUnescape(raw); err == nil && decoded != raw {
		markers = append(markers, decoded)
	}
	for segment := range strings.SplitSeq(base.Path, "/") {
		// Общий публичный сегмент встречается и в адресах статей этой ленты.
		if base.Host == "habr.com" && segment == "articles" ||
			raw == "https://www.toptal.com/developers/blog.rss" && segment == "developers" {
			continue
		}
		if len(segment) >= markerMinBytes {
			markers = append(markers, segment)
		}
	}
	for pair := range strings.SplitSeq(base.RawQuery, "&") {
		key, value, _ := strings.Cut(pair, "=")
		// Весь query уже проверен; издатель может смешать '+' и '%20'.
		v, _ := url.QueryUnescape(value)
		_, err := httpclient.ValidateURL("https://" + base.Host + "/?" + key)
		if v == "" || err == nil && len(v) < markerMinBytes {
			continue
		}
		markers = append(markers, v)
		if value != v {
			literal, _ := url.PathUnescape(value)
			markers = append(markers, value, literal)
		}
		if strings.Contains(v, " ") {
			markers = append(markers, strings.ReplaceAll(v, " ", "+"))
		}
	}
	for i, m := range markers {
		markers[i] = strings.ToLower(m)
	}
	return markers
}

var percentByte = regexp.MustCompile(`%[0-9a-fA-F]{2}`)

func (markers feedMarkers) contains(text string) bool {
	if text == "" || len(markers) == 0 {
		return false
	}
	// Однократное декодирование, даже если в заголовке рядом есть обычный знак %.
	var decoded string
	if strings.Contains(text, "%") {
		decoded = percentByte.ReplaceAllStringFunc(text, func(raw string) string {
			v, _ := url.PathUnescape(raw)
			return v
		})
		decoded = strings.ToLower(decoded)
	}
	text = strings.ToLower(text)
	for _, m := range markers {
		if strings.Contains(text, m) || strings.Contains(decoded, m) {
			return true
		}
	}
	return false
}

// ReflectsFeed проверяет прежние данные при переносе по тем же правилам, что и новый выпуск.
func ReflectsFeed(base, link *url.URL, fields ...string) bool {
	markers := markersFor(base)
	if link != nil && markers.rejects(base, link) {
		return true
	}
	for _, field := range fields {
		if markers.contains(field) {
			return true
		}
	}
	return false
}

func (markers feedMarkers) clean(text string) string {
	if markers.contains(text) {
		return ""
	}
	return text
}

func (markers feedMarkers) rejects(base, link *url.URL) bool {
	if markers.contains(link.RequestURI()) {
		return true
	}
	if link.Host == base.Host {
		return (link.Path == base.Path || link.Path == "" && base.Path == "/") && link.RawQuery == base.RawQuery
	}
	// Короткий токен может совпасть со схемой, доменом адаптера или зоной.
	for _, domain := range source.Domains() {
		if link.Host == domain {
			return false
		}
		if prefix, ok := strings.CutSuffix(link.Host, "."+domain); ok {
			return markers.contains(prefix)
		}
	}
	zone := strings.LastIndexByte(link.Host, '.')
	for _, m := range markers {
		if i := strings.Index(link.Host, m); i >= 0 && (i < zone || len(m) >= markerMinBytes) {
			return true
		}
	}
	return false
}
