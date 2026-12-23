package store

import (
	"errors"

	"golang.org/x/sys/unix"
)

func localFilesystem(fd int) error {
	var fs unix.Statfs_t
	if err := unix.Fstatfs(fd, &fs); err != nil {
		return err
	}
	if fs.Flags&unix.MNT_LOCAL == 0 {
		return errors.New("нужна локальная файловая система")
	}
	return nil
}
