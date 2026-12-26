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

type localReader struct{ *store.Store }

func (l localReader) Snapshot(ctx context.Context, id source.ArticleID, version int64) (store.Snapshot, error) {
	return store.GetSnapshot(ctx, l.DB, id, version)
}
func (l localReader) ReadArtifact(ctx context.Context, a store.Artifact) ([]byte, error) {
	return archive.ReadVerified(ctx, l.Dir, a)
}
func (l localReader) ReadImage(ctx context.Context, id source.ArticleID, version int64, hash string) ([]byte, string, error) {
	sn, err := l.Snapshot(ctx, id, version)
	if err != nil {
		return nil, "", err
	}
	img, mime, err := store.JobImage(ctx, l.DB, store.Job{ArticleID: id, HTMLID: sn.HTML.ID}, hash)
	if err != nil {
		return nil, "", err
	}
	data, err := l.ReadArtifact(ctx, img)
	return data, mime, err
}
func (l localReader) Find(ctx context.Context, v url.Values) (search.Results, error) {
	return search.Find(ctx, l.Store, v)
}
func (l localReader) Fragment(ctx context.Context, id source.ArticleID, snapshot int64, number int, version string) (search.Evidence, error) {
	return search.Fragment(ctx, l.Store, id, snapshot, number, version)
}

func damaged(err error) bool { return archive.Damaged(err) || errors.Is(err, fs.ErrNotExist) }
