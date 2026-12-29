// Package archive publishes and verifies immutable article content.
package archive

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"unicode/utf8"

	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

func digest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func validContent(kind string, data []byte) bool {
	if kind != "img" {
		return utf8.Valid(data) && len(bytes.TrimSpace(data)) > 0
	}
	switch http.DetectContentType(data) {
	case "image/png", "image/jpeg", "image/gif", "image/webp":
		return true
	}
	return false
}

// Describe validates content and reserves its immutable name before storage I/O.
func Describe(id source.ArticleID, kind, origin string, data []byte) (store.Artifact, error) {
	var nonce [16]byte
	rand.Read(nonce[:])
	name := hex.EncodeToString(nonce[:]) + "." + kind
	a := store.Artifact{ArticleID: id, Kind: kind, HTMLOrigin: origin, Size: int64(len(data)),
		Key: "objects/" + string(id) + "/" + name, SHA256: digest(data)}
	if a.Validate() != nil || !validContent(kind, data) {
		return store.Artifact{}, store.ErrInvalid
	}
	return a, nil
}

// Damaged distinguishes missing or invalid content from an operational I/O failure.
func Damaged(err error) bool {
	return errors.Is(err, store.ErrInvalid) || errors.Is(err, store.ErrConflict) || errors.Is(err, store.ErrNotFound)
}

// BlobReader opens one object without giving the reader permission to change it.
type BlobReader interface {
	Open(context.Context, string) (io.ReadCloser, error)
}

// ReadBlobVerified verifies a registered object independently of S3 metadata and ETag.
func ReadBlobVerified(ctx context.Context, blobs BlobReader, a store.Artifact) ([]byte, error) {
	if err := a.Validate(); err != nil {
		return nil, err
	}
	r, err := blobs.Open(ctx, a.Key)
	if err != nil {
		return nil, err
	}
	data, err := readContent(ctx, r, a)
	if err := errors.Join(err, r.Close()); err != nil {
		return nil, err
	}
	return data, nil
}

// Matches checks incoming bytes against an existing reservation, never a new key.
func Matches(a store.Artifact, data []byte) bool {
	return a.Validate() == nil && int64(len(data)) == a.Size && digest(data) == a.SHA256 && validContent(a.Kind, data)
}

func readContent(ctx context.Context, r io.Reader, a store.Artifact) ([]byte, error) {
	// Read one byte past the declared size and require clean EOF, even over HTTP.
	buf := bytes.NewBuffer(make([]byte, 0, a.Size+bytes.MinRead+1))
	_, err := buf.ReadFrom(io.LimitReader(r, a.Size+1))
	if err != nil {
		return nil, err
	}
	data := buf.Bytes()
	if !Matches(a, data) {
		return nil, store.ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return data, nil
}
