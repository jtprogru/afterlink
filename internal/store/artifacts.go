package store

import (
	"regexp"

	"github.com/jtprogru/afterlink/internal/source"
)

type Artifact struct {
	ID                            int64
	ArticleID                     source.ArticleID
	Kind, Key, SHA256, HTMLOrigin string
	Size                          int64
}

var (
	artifactKey    = regexp.MustCompile(`^objects/([0-9a-f]{64})/[0-9a-f]{32}\.(html|md|img)$`)
	artifactDigest = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// ParseArtifactKey returns the kind only for a canonical key owned by id.
func ParseArtifactKey(id source.ArticleID, key string) (string, error) {
	parts := artifactKey.FindStringSubmatch(key)
	if parts == nil || parts[1] != string(id) {
		return "", ErrInvalid
	}
	return parts[2], nil
}

func (a Artifact) Validate() error {
	kind, err := ParseArtifactKey(a.ArticleID, a.Key)
	if err != nil || kind != a.Kind || !artifactDigest.MatchString(a.SHA256) || a.Size <= 0 {
		return ErrInvalid
	}
	switch a.Kind {
	case "html":
		if (a.HTMLOrigin != "auto" || a.Size > 8<<20) && (a.HTMLOrigin != "manual" || a.Size > 20<<20) {
			return ErrInvalid
		}
	case "md":
		if a.HTMLOrigin != "" || a.Size > 32<<20 {
			return ErrInvalid
		}
	case "img":
		if a.HTMLOrigin != "" || a.Size > 8<<20 {
			return ErrInvalid
		}
	}
	return nil
}
