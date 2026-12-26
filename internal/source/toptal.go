package source

import (
	"net/url"
	"regexp"
	"strings"
)

var toptalPath = regexp.MustCompile(`^/developers/([a-z0-9]+(?:-[a-z0-9]+)*)/([a-z0-9]+(?:-[a-z0-9]+)*)/?$`)

func parseToptal(u url.URL) (string, string) {
	if u.Host != "www.toptal.com" {
		return "", ""
	}
	m := toptalPath.FindStringSubmatch(u.Path)
	if m == nil {
		return "", ""
	}
	switch m[1] {
	case "blog", "resume", "jobs", "freelance-jobs":
		return "", ""
	}
	switch m[2] {
	case "interview-questions", "hiring-guide", "jobs", "freelance-jobs":
		return "", ""
	}
	path := strings.TrimSuffix(u.Path, "/")
	// В PostgreSQL ключ целиком входит в уникальный B-tree (adapter, external_key).
	if len(path[1:]) > 2048 {
		return "", ""
	}
	return path[1:], path
}
