package web

import (
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/jtprogru/afterlink/internal/catalog"
	"github.com/jtprogru/afterlink/internal/search"
)

func onlyFields(q url.Values, names ...string) bool {
	for k, v := range q {
		if len(v) != 1 || !slices.Contains(names, k) {
			return false
		}
	}
	return true
}

func positiveID(value string) bool {
	n, err := strconv.ParseUint(value, 10, 63)
	return err == nil && n > 0
}

// A theme change can return to a detail screen, but its own return is a list, never another detail.
func validTarget(raw string, detail bool) bool {
	if !strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "//") || strings.ContainsAny(raw, "\\\r\n") {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u.RawPath != "" || u.RawFragment != "" || u.ForceQuery {
		return false
	}
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil || !validFields(q) {
		return false
	}
	for _, v := range q {
		if len(v) != 1 || strings.ContainsAny(v[0], "\r\n") {
			return false
		}
	}
	fragment := u.Fragment
	switch u.Path {
	case "/":
		if !onlyFields(q, "suggestion", "another", "older") || q.Has("suggestion") && q.Has("another") {
			return false
		}
		for _, v := range q {
			if !validArticleID(v[0]) {
				return false
			}
		}
		return fragment == "" || fragment == "suggestion" || fragment == "discovery"
	case "/catalog":
		_, err := catalog.Parse(q)
		return err == nil && (fragment == "" || fragment == "articles" || strings.HasPrefix(fragment, "article-") && validArticleID(strings.TrimPrefix(fragment, "article-")))
	case "/collection":
		_, err := catalog.ParseCollection(q)
		return err == nil && fragment == ""
	case "/processing":
		if fragment != "" {
			kind, id, _ := strings.Cut(fragment, "-")
			if (kind != "job" && kind != "batch") || !positiveID(id) {
				return false
			}
		}
		if !onlyFields(q, "limit", "period", "cap", "zone", "status") || !validJobStatus(q.Get("status")) {
			return false
		}
		if v := q.Get("limit"); v != "" && !positiveID(v) {
			return false
		}
		if q.Has("period") || q.Has("cap") || q.Has("zone") {
			plan, err := scheduleFields(q)
			return err == nil && plan.Validate() == nil
		}
		return true
	case "/sources":
		return fragment == "" && validSourcesQuery(q)
	case "/inbox":
		_, ok := parseInbox(q)
		return fragment == "" && ok
	case "/search":
		return fragment == "" && search.ValidateQuery(q) == nil
	}
	if !detail || q.Has("return") && !validTarget(q.Get("return"), false) {
		return false
	}
	parts := strings.Split(strings.TrimPrefix(u.Path, "/"), "/")
	if len(parts) < 2 || !validArticleID(parts[1]) {
		return false
	}
	switch parts[0] {
	case "articles":
		if !onlyFields(q, "return", "snapshot_id") || q.Has("snapshot_id") && !positiveID(q.Get("snapshot_id")) {
			return false
		}
		switch len(parts) {
		case 2:
			return fragment == "" || fragment == "history"
		case 3:
			return parts[2] == "read" && fragment == ""
		case 5:
			return parts[2] == "snapshots" && positiveID(parts[3]) && parts[4] == "read" && !q.Has("snapshot_id") && fragment == ""
		}
	case "search":
		return len(parts) == 5 && positiveID(parts[2]) && parts[3] == "blocks" && positiveID(parts[4]) && q.Get("version") == search.MapVersion && onlyFields(q, "version", "return") && fragment == ""
	}
	return false
}
