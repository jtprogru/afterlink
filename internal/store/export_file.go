package store

import (
	"context"
	"crypto/rand"
	"errors"
	"io"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// PublishExport создаёт новый файл, не заменяя даже висячую ссылку.
func PublishExport(ctx context.Context, path string, write func(io.Writer) error) (err error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || path == "/" {
		return ErrInvalid
	}
	dir, err := openExportDir(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, dir.Close()) }()
	fd := int(dir.Fd())
	if err := ctx.Err(); err != nil {
		return err
	}
	tmp := ".afterlink-export-" + rand.Text()
	raw, err := unix.Openat(fd, tmp, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0600)
	if err != nil {
		return err
	}
	file := os.NewFile(uintptr(raw), tmp)
	var created, current unix.Stat_t
	if err = unix.Fstat(raw, &created); err != nil {
		return errors.Join(err, file.Close(), unix.Unlinkat(fd, tmp, 0))
	}
	if err = file.Chmod(0600); err == nil {
		err = write(file)
	}
	if err == nil {
		err = file.Sync()
	}
	err = errors.Join(err, file.Close(), ctx.Err())
	if statErr := unix.Fstatat(fd, tmp, &current, unix.AT_SYMLINK_NOFOLLOW); statErr != nil || current.Dev != created.Dev || current.Ino != created.Ino {
		return errors.Join(err, statErr, ErrConflict)
	}
	if err == nil {
		err = unix.Linkat(fd, tmp, fd, filepath.Base(path), 0)
	}
	return errors.Join(err, unix.Unlinkat(fd, tmp, 0), dir.Sync())
}
