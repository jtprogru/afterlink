// Package catalog selects articles from a single, newest-first metadata snapshot.
package catalog

import (
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

var Sizes = []int{10, 25, 50, 100, 500}
var Statuses = []string{"total", "saved", "waiting", "html", "check", "errors"}
var Facets = []string{"topic", "year", "author", "label", "complexity"}
var Flags = []string{"readable", "manual_html", "attention", "unavailable", "known"}

type Query struct {
	Values         url.Values
	Page, Size     int
	Sort, Status   string
	SubscriptionID int64
	Filtered       bool
}

// Parse also validates catalog return URLs, so it only accepts recognized keys.
func Parse(v url.Values) (Query, error) {
	q := Query{Values: make(url.Values), Page: 1, Size: 25, Status: "total", Sort: "added"}
	for key, fields := range v {
		if len(fields) != 1 || strings.ContainsAny(fields[0], "\r\n") {
			return Query{}, store.ErrInvalid
		}
		value := fields[0]
		switch key {
		case "page", "size", "subscription_id":
			if key == "subscription_id" && value == "" {
				continue
			}
			n, err := strconv.ParseUint(value, 10, 63)
			if err != nil || n == 0 {
				return Query{}, store.ErrInvalid
			}
			switch key {
			case "page":
				q.Page = int(n)
			case "size":
				q.Size = int(n)
				if !slices.Contains(Sizes, q.Size) {
					return Query{}, store.ErrInvalid
				}
			case "subscription_id":
				q.SubscriptionID = int64(n)
			}
			value = strconv.FormatUint(n, 10)
		case "status":
			if !slices.Contains(Statuses, value) {
				return Query{}, store.ErrInvalid
			}
			q.Status = value
		case "sort":
			if value != "added" && value != "published" && value != "title" {
				return Query{}, store.ErrInvalid
			}
			q.Sort = value
		case "site":
			if value != "" && !slices.Contains(source.Domains(), value) {
				return Query{}, store.ErrInvalid
			}
		case "year":
			if value != "" {
				n, err := strconv.ParseUint(value, 10, 16)
				if err != nil || len(value) != 4 || n == 0 {
					return Query{}, store.ErrInvalid
				}
			}
		default:
			switch {
			case key == "q" || slices.Contains(Facets, key):
				value = strings.TrimSpace(value)
			case key == "missing" || slices.Contains(Flags, key):
				if value != "1" {
					return Query{}, store.ErrInvalid
				}
			default:
				return Query{}, store.ErrInvalid
			}
		}
		if value != "" {
			q.Values.Set(key, value)
			if key != "page" && key != "size" && key != "sort" && (key != "status" || value != "total") {
				q.Filtered = true
			}
		}
	}
	return q, nil
}
