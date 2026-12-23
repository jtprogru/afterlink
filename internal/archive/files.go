// Package archive publishes and verifies immutable local files.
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
	"os"
	"path/filepath"
	"unicode/utf8"

	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
	"golang.org/x/sys/unix"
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

func Put(ctx context.Context, dir string, id source.ArticleID, kind, origin string, data []byte) (store.Artifact, error) {
	if err := ctx.Err(); err != nil {
		return store.Artifact{}, err
	}
	var nonce [16]byte
	rand.Read(nonce[:])
	name := hex.EncodeToString(nonce[:]) + "." + kind
	a := store.Artifact{ArticleID: id, Kind: kind, HTMLOrigin: origin, Size: int64(len(data)),
		Key: "objects/" + string(id) + "/" + name, SHA256: digest(data)}
	if a.Validate() != nil || !validContent(kind, data) {
		return store.Artifact{}, store.ErrInvalid
	}
	folder, err := store.OpenArtifactDir(dir, id, true)
	if err != nil {
		return store.Artifact{}, err
	}
	if err := errors.Join(publish(int(folder.Fd()), name, data), folder.Close()); err != nil {
		return store.Artifact{}, err
	}
	if _, err := ReadVerified(ctx, dir, a); err != nil {
		return store.Artifact{}, err
	}
	return a, nil
}

func publish(dir int, name string, data []byte) error {
	tmp := ".tmp-" + rand.Text()
	fd, err := unix.Openat(dir, tmp, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0600)
	if err != nil {
		return err
	}
	f := os.NewFile(uintptr(fd), tmp)
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err == nil {
		err = unix.Linkat(dir, tmp, dir, name, 0)
	}
	return errors.Join(err, unix.Unlinkat(dir, tmp, 0), unix.Fsync(dir))
}

func ReadVerified(ctx context.Context, dir string, a store.Artifact) (data []byte, err error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := a.Validate(); err != nil {
		return nil, err
	}
	folder, err := store.OpenArtifactDir(dir, a.ArticleID, false)
	if err != nil {
		return nil, err
	}
	closeFile := func(f *os.File) {
		if closeErr := f.Close(); err == nil && closeErr != nil {
			data, err = nil, closeErr
		}
	}
	defer closeFile(folder)
	parent := int(folder.Fd())
	name := filepath.Base(a.Key)
	// Reject devices, FIFOs and hard links (including the SQLite file) before open.
	var entry unix.Stat_t
	if err := unix.Fstatat(parent, name, &entry, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return nil, err
	}
	if entry.Mode != unix.S_IFREG|0600 || entry.Nlink != 1 || int(entry.Uid) != os.Geteuid() {
		return nil, store.ErrInvalid
	}
	fd, err := unix.Openat(parent, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK|unix.O_NOCTTY, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), name)
	defer closeFile(f)
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return nil, err
	}
	if st.Dev != entry.Dev || st.Ino != entry.Ino || st.Mode != entry.Mode || st.Nlink != 1 || st.Uid != entry.Uid || st.Size != a.Size {
		return nil, store.ErrInvalid
	}
	data = make([]byte, a.Size+1)
	n, err := io.ReadFull(f, data)
	if err != nil && err != io.ErrUnexpectedEOF && err != io.EOF {
		return nil, err
	}
	if int64(n) != a.Size || digest(data[:n]) != a.SHA256 || !validContent(a.Kind, data[:n]) {
		return nil, store.ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return data[:n], nil
}
