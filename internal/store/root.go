package store

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"golang.org/x/sys/unix"
)

const (
	markerName     = ".afterlink"
	pendingName    = ".afterlink-init"
	directoryFlags = unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC | unix.O_RDONLY
)

type databaseFile struct {
	dev int64
	ino uint64
}

type rootBinding struct {
	databaseFile
	dir     string
	rootIno uint64
}

type libraryRoot struct {
	*os.File
	rootBinding
}

func openRoot(dir string, create bool) (*libraryRoot, error) {
	dir = strings.TrimRight(dir, "/")
	headerMu.Lock()
	var pinned rootBinding
	for b := range openRoots {
		if b.dir == dir {
			pinned = b
			break
		}
	}
	headerMu.Unlock()
	return openBoundRoot(dir, create, pinned)
}

func (b rootBinding) check() error {
	r, err := openBoundRoot(b.dir, false, b)
	if err != nil {
		return err
	}
	return r.Close()
}

func openBoundRoot(dir string, create bool, pinned rootBinding) (*libraryRoot, error) {
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir {
		return nil, errors.New("нужен абсолютный физический путь к каталогу библиотеки")
	}
	fd, err := unix.Open("/", directoryFlags, 0)
	if err != nil {
		return nil, err
	}
	parts := strings.Split(dir[1:], "/")
	for i, part := range parts {
		next, err := unix.Openat(fd, part, directoryFlags, 0)
		if err == unix.ENOENT && create && pinned.dir == "" && i == len(parts)-1 {
			if err = localFilesystem(fd); err == nil {
				err = unix.Mkdirat(fd, part, 0700)
			}
			if err == nil {
				err = unix.Fsync(fd)
			}
			if err == nil {
				next, err = unix.Openat(fd, part, directoryFlags, 0)
			}
		}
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
	b := rootBinding{databaseFile: databaseFile{dev: int64(st.Dev)}, dir: dir, rootIno: st.Ino}
	r := &libraryRoot{os.NewFile(uintptr(fd), dir), b}
	if pinned.dir != "" {
		if err := unix.Fstatat(fd, databaseName, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			_ = r.Close()
			return nil, err
		}
		r.ino = st.Ino
		if !r.privateFile(&st) || r.rootBinding != pinned {
			_ = r.Close()
			return nil, errors.New("каталог или файл библиотеки подменён")
		}
	}
	return r, nil
}

func (r *libraryRoot) prepare() error {
	names, err := r.Readdirnames(1)
	if err != nil && err != io.EOF {
		return err
	}
	if len(names) != 0 {
		return errors.New("каталог библиотеки не пуст")
	}
	// Сам файл БД служит постоянной блокировкой: проигравший init не удаляет ничего.
	fd := int(r.Fd())
	db, err := unix.Openat(fd, databaseName, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_CLOEXEC, 0600)
	if err != nil {
		return fmt.Errorf("создание файла библиотеки: %w", err)
	}
	if err := unix.Close(db); err != nil {
		return err
	}
	if _, err := r.Seek(0, 0); err != nil {
		return err
	}
	names, err = r.Readdirnames(2)
	if err != nil {
		return err
	}
	if len(names) != 1 || names[0] != databaseName {
		return errors.New("каталог изменился во время инициализации")
	}
	if err := unix.Mkdirat(fd, "objects", 0700); err != nil {
		return err
	}
	return r.checkFiles(false)
}

func marker(id string) string {
	return fmt.Sprintf("%s %x\n", id, sha256.Sum256([]byte(schema)))
}

func (r *libraryRoot) publish(id string) error {
	fd := int(r.Fd())
	tmp, err := unix.Openat(fd, pendingName, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_CLOEXEC, 0600)
	if err != nil {
		return err
	}
	file := os.NewFile(uintptr(tmp), pendingName)
	if _, err := file.WriteString(marker(id)); err != nil {
		return errors.Join(err, file.Close())
	}
	if err := errors.Join(file.Sync(), file.Close(), r.Sync()); err != nil {
		return err
	}
	// Публикация маркера одновременно проверяет поддержку ссылок без замены имени.
	if err := unix.Linkat(fd, pendingName, fd, markerName, 0); err != nil {
		return err
	}
	if err := r.Sync(); err != nil {
		return err
	}
	if err := unix.Unlinkat(fd, pendingName, 0); err != nil {
		return err
	}
	return r.Sync()
}

func (r *libraryRoot) instanceID() (string, error) {
	fd := int(r.Fd())
	var st unix.Stat_t
	if err := unix.Fstatat(fd, pendingName, &st, unix.AT_SYMLINK_NOFOLLOW); err != unix.ENOENT {
		return "", errors.New("инициализация не завершена")
	}
	// Закрытие маркера, подменённого жёсткой ссылкой на БД, сняло бы её POSIX-блокировки.
	if err := unix.Fstatat(fd, markerName, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return "", err
	}
	if !r.privateFile(&st) || st.Size > 256 {
		return "", errors.New("неверный файл маркера")
	}
	ino := st.Ino
	m, err := unix.Openat(fd, markerName, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return "", err
	}
	file := os.NewFile(uintptr(m), markerName)
	defer func() { _ = file.Close() }()
	if err := unix.Fstat(m, &st); err != nil {
		return "", err
	}
	if !r.privateFile(&st) || st.Ino != ino || st.Size > 256 {
		return "", errors.New("неверный файл маркера")
	}
	data, err := io.ReadAll(io.LimitReader(file, 257))
	if err != nil {
		return "", err
	}
	id, _, _ := strings.Cut(string(data), " ")
	if id == "" || string(data) != marker(id) {
		return "", errors.New("неверный маркер или формат библиотеки")
	}
	return id, r.checkFiles(true)
}

func (r *libraryRoot) privateFile(st *unix.Stat_t) bool {
	return int64(st.Dev) == r.dev && int(st.Uid) == os.Geteuid() && st.Nlink == 1 && st.Mode == unix.S_IFREG|0600
}

func (r *libraryRoot) checkFiles(ready bool) error {
	fd := int(r.Fd())
	var st unix.Stat_t
	if err := unix.Fstatat(fd, "objects", &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return err
	}
	if int64(st.Dev) != r.dev || int(st.Uid) != os.Geteuid() || st.Mode != unix.S_IFDIR|0700 {
		return errors.New("неверный каталог объектов")
	}
	if err := unix.Fstatat(fd, databaseName, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return err
	}
	if !r.privateFile(&st) || (st.Size > 0) != ready {
		return errors.New("неверный файл библиотеки")
	}
	r.ino = st.Ino
	for _, suffix := range []string{"-journal", "-wal", "-shm"} {
		err := unix.Fstatat(fd, databaseName+suffix, &st, unix.AT_SYMLINK_NOFOLLOW)
		if err == unix.ENOENT {
			continue
		}
		if err != nil {
			return err
		}
		if !ready || suffix != "-journal" || !r.privateFile(&st) {
			return errors.New("неверный журнал библиотеки")
		}
	}
	return nil
}

// Даже mode=ro создаёт -wal и -shm при открытии чужой базы в режиме WAL.
// Проверяем заголовок только до первого подключения: закрытие стороннего fd
// снимает все POSIX-блокировки процесса на этом файле.
var (
	headerMu  sync.Mutex
	openRoots = make(map[rootBinding]int)
)

func (r *libraryRoot) acquire() (func(), error) {
	key := r.rootBinding
	headerMu.Lock()
	defer headerMu.Unlock()
	var alreadyOpen bool
	for b := range openRoots {
		if b.dir == key.dir && b != key {
			return nil, errors.New("каталог или файл библиотеки подменён")
		}
		if b.databaseFile == key.databaseFile {
			alreadyOpen = true
		}
	}
	if !alreadyOpen {
		if err := r.checkHeader(); err != nil {
			return nil, err
		}
	}
	openRoots[key]++
	return sync.OnceFunc(func() {
		headerMu.Lock()
		defer headerMu.Unlock()
		openRoots[key]--
		if openRoots[key] == 0 {
			delete(openRoots, key)
		}
	}), nil
}

func (r *libraryRoot) checkHeader() error {
	fd, err := unix.Openat(int(r.Fd()), databaseName, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(fd) }()
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return err
	}
	if !r.privateFile(&st) || st.Ino != r.ino {
		return errors.New("файл библиотеки подменён")
	}
	var header [20]byte
	if _, err := unix.Pread(fd, header[:], 0); err != nil {
		return err
	}
	if string(header[:16]) != "SQLite format 3\x00" || header[18] != 1 || header[19] != 1 {
		return errors.New("неверный формат файла библиотеки")
	}
	return nil
}
