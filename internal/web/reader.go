package web

import (
	"context"
	"errors"
	"io/fs"
	"net/url"

	"github.com/jtprogru/afterlink/internal/archive"
	"github.com/jtprogru/afterlink/internal/search"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

// Reader deliberately excludes publication, queue management and damage marking.
type Reader interface {
	Health(context.Context) error
	Library(context.Context) (store.Library, error)
	Card(context.Context, source.ArticleID) (store.ArticleCard, error)
	ArticleTarget(context.Context, source.ArticleID) (source.Address, int64, bool, error)
	Snapshot(context.Context, source.ArticleID, int64) (store.Snapshot, error)
	ReadArtifact(context.Context, store.Artifact) ([]byte, error)
	ImageHashes(context.Context, store.Artifact) (map[string]bool, error)
	ReadImage(context.Context, source.ArticleID, int64, string) ([]byte, string, error)
	Find(context.Context, url.Values) (search.Results, error)
	Fragment(context.Context, source.ArticleID, int64, int, string) (search.Evidence, error)
}

func damaged(err error) bool { return archive.Damaged(err) || errors.Is(err, fs.ErrNotExist) }
