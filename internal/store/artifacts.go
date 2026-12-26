package store

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"regexp"

	"github.com/jtprogru/afterlink/internal/source"
	"golang.org/x/sys/unix"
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

// OpenArtifactDir anchors archive I/O to the same physical root and volume as the database.
func OpenArtifactDir(dir string, id source.ArticleID, create bool) (*os.File, error) {
	if _, err := source.ParseArticleID(string(id)); err != nil {
		return nil, ErrInvalid
	}
	root, err := openRoot(dir, false)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	objects, err := root.openDirectory(int(root.Fd()), "objects")
	if err != nil {
		return nil, err
	}
	defer func() { _ = objects.Close() }()
	if create {
		if err := unix.Mkdirat(int(objects.Fd()), string(id), 0700); err != nil && err != unix.EEXIST {
			return nil, err
		}
		// Another writer may have created the directory but not synced it yet.
		if err := objects.Sync(); err != nil {
			return nil, err
		}
	}
	return root.openDirectory(int(objects.Fd()), string(id))
}

func (root *libraryRoot) openDirectory(parent int, name string) (*os.File, error) {
	fd, err := unix.Openat(parent, name, directoryFlags, 0)
	if err != nil {
		return nil, err
	}
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		_ = unix.Close(fd)
		return nil, err
	}
	if int64(st.Dev) != root.dev || int(st.Uid) != os.Geteuid() || st.Mode != unix.S_IFDIR|0700 {
		_ = unix.Close(fd)
		return nil, ErrInvalid
	}
	return os.NewFile(uintptr(fd), name), nil
}

func InsertArtifact(ctx context.Context, tx *sql.Tx, a Artifact) (int64, error) {
	if err := a.Validate(); err != nil {
		return 0, err
	}
	var id int64
	err := tx.QueryRowContext(ctx, `INSERT INTO artifacts(article_id,kind,key,size,sha256,html_origin)
		VALUES(?,?,?,?,?,nullif(?,'')) RETURNING id`, a.ArticleID, a.Kind, a.Key, a.Size, a.SHA256, a.HTMLOrigin).Scan(&id)
	return id, err
}

func ArtifactByID(ctx context.Context, q Queryer, id source.ArticleID, artifactID int64) (Artifact, error) {
	a := Artifact{ID: artifactID, ArticleID: id}
	err := q.QueryRowContext(ctx, `SELECT kind,key,size,sha256,coalesce(html_origin,'') FROM artifacts
		WHERE article_id=? AND id=?`, id, artifactID).Scan(&a.Kind, &a.Key, &a.Size, &a.SHA256, &a.HTMLOrigin)
	if errors.Is(err, sql.ErrNoRows) {
		return Artifact{}, ErrNotFound
	}
	if err != nil {
		return Artifact{}, err
	}
	if err := a.Validate(); err != nil {
		return Artifact{}, err
	}
	return a, nil
}
