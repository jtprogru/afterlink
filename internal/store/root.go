package store

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"golang.org/x/sys/unix"
)

func openExportDir(dir string) (*os.File, error) {
	if dir == "/" {
		return nil, ErrInvalid
	}
	const flags = unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC | unix.O_RDONLY
	fd, err := unix.Open("/", flags, 0)
	if err != nil {
		return nil, err
	}
	for part := range strings.SplitSeq(dir[1:], "/") {
		next, err := unix.Openat(fd, part, flags, 0)
		_ = unix.Close(fd)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", part, err)
		}
		fd = next
	}
	var st unix.Stat_t
	if err = unix.Fstat(fd, &st); err == nil {
		err = localFilesystem(fd)
	}
	if err != nil {
		_ = unix.Close(fd)
		return nil, err
	}
	if int(st.Uid) != os.Geteuid() || st.Mode&07777 != 0700 {
		_ = unix.Close(fd)
		return nil, errors.New("нужен собственный каталог с правами 0700")
	}
	return os.NewFile(uintptr(fd), dir), nil
}
