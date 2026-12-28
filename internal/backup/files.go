// Package backup создаёт и проверяет файлы холодной копии без подключения к хранилищам.
package backup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jtprogru/afterlink/internal/archive"
	"github.com/jtprogru/afterlink/internal/postgres"
	"github.com/jtprogru/afterlink/internal/store"
	"golang.org/x/sys/unix"
)

const manifestName = "manifest.json"
const manifestSum = "manifest.sha256"

func currentSchema(version int) bool { return version == postgres.SchemaVersion }
func legacySchema(version int) bool  { return version == 10 || version == 11 }

type Manifest struct {
	Library, Build, DumpSHA256, ArticlesSHA256, FeedsSHA256 string
	Schema                                                  int
	Created                                                 time.Time
	Stats                                                   postgres.ArchiveStats
	Objects                                                 []store.Artifact
	Snapshots, Unfinished                                   int
}

type Files struct{ dir *os.File }

func Open(dir string) (*Files, error) { return openDir(dir, false) }
func (f *Files) Close() error         { return f.dir.Close() }

func checkDir(fd int) error {
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return err
	}
	if int(st.Uid) != os.Geteuid() || st.Mode != unix.S_IFDIR|0700 {
		return errors.New("нужен собственный каталог с правами 0700")
	}
	return nil
}

func openDir(dir string, create bool) (*Files, error) {
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir || dir == "/" {
		return nil, errors.New("нужен абсолютный физический путь к каталогу копии")
	}
	const flags = unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC | unix.O_RDONLY
	fd, err := unix.Open("/", flags, 0)
	if err != nil {
		return nil, err
	}
	parts := strings.Split(dir[1:], "/")
	for i, part := range parts {
		if create && i == len(parts)-1 {
			if err = checkDir(fd); err == nil {
				err = unix.Mkdirat(fd, part, 0700)
			}
			if err == nil {
				err = unix.Fsync(fd)
			}
			if err != nil {
				return nil, errors.Join(err, unix.Close(fd))
			}
		}
		next, err := unix.Openat(fd, part, flags, 0)
		_ = unix.Close(fd)
		if err != nil {
			return nil, err
		}
		fd = next
	}
	if err := checkDir(fd); err != nil {
		return nil, errors.Join(err, unix.Close(fd))
	}
	return &Files{os.NewFile(uintptr(fd), dir)}, nil
}

func validName(name string) bool {
	return name != "" && name != "." && name != ".." && !strings.Contains(name, "/")
}

func (f *Files) Write(name string, write func(io.Writer) error) error {
	if !validName(name) || strings.EqualFold(name, manifestName) {
		return store.ErrInvalid
	}
	fd, err := unix.Openat(int(f.dir.Fd()), name, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
	if err != nil {
		return err
	}
	file := os.NewFile(uintptr(fd), name)
	if err = file.Chmod(0600); err == nil {
		err = write(file)
	}
	if err == nil {
		err = file.Sync()
	}
	return errors.Join(err, file.Close())
}

func (f *Files) Read(name string) (*os.File, error) {
	if !validName(name) {
		return nil, store.ErrInvalid
	}
	parent := int(f.dir.Fd())
	var entry, st unix.Stat_t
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
	if err := unix.Fstat(fd, &st); err != nil {
		return nil, errors.Join(err, unix.Close(fd))
	}
	if st.Dev != entry.Dev || st.Ino != entry.Ino || st.Mode != entry.Mode || st.Nlink != 1 || st.Uid != entry.Uid {
		return nil, errors.Join(store.ErrInvalid, unix.Close(fd))
	}
	return os.NewFile(uintptr(fd), name), nil
}

func blobName(key string) string { return fmt.Sprintf("%x.blob", sha256.Sum256([]byte(key))) }

func (f *Files) SaveObject(a store.Artifact, data []byte) error {
	if !archive.Matches(a, data) {
		return store.ErrInvalid
	}
	return f.Write(blobName(a.Key), func(w io.Writer) error {
		_, err := w.Write(data)
		return err
	})
}

func (f *Files) Open(ctx context.Context, key string) (io.ReadCloser, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	r, err := f.Read(blobName(key))
	if err != nil {
		return nil, err
	}
	return r, nil
}

type contextReader struct {
	ctx context.Context
	r   io.Reader
}

func (r contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(p)
}

func (f *Files) Digest(name string) (string, error) {
	sum, _, err := f.digest(context.Background(), name)
	return sum, err
}

func (f *Files) digest(ctx context.Context, name string) (string, int64, error) {
	r, err := f.Read(name)
	if err != nil {
		return "", 0, err
	}
	h := sha256.New()
	n, err := io.Copy(h, contextReader{ctx, r})
	if err := errors.Join(err, r.Close()); err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

func (m *Manifest) check(ctx context.Context, f *Files, creating bool, acceptSchema func(int) bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	id, err := hex.DecodeString(m.Library)
	if err != nil || len(id) != 16 || m.Library != strings.ToLower(m.Library) || !acceptSchema(m.Schema) ||
		strings.TrimSpace(m.Build) == "" || m.Created.IsZero() || m.Snapshots < 0 || m.Unfinished < 0 ||
		m.Stats.Objects != len(m.Objects) || m.Stats.NotUploaded < 0 || m.Stats.Unreferenced != 0 || m.Stats.UnreferencedBytes != 0 {
		return errors.New("неверный манифест копии")
	}
	sums := map[string]*string{
		"postgres.dump": &m.DumpSHA256,
		"articles.txt":  &m.ArticlesSHA256,
		"feeds.json":    &m.FeedsSHA256,
	}
	want := make(map[string]bool, len(m.Objects)+4)
	for name := range sums {
		want[name] = true
	}
	if !creating {
		want[manifestName] = true
		want[manifestSum] = true
	}
	var size int64
	for _, a := range m.Objects {
		name := blobName(a.Key)
		if want[name] {
			return errors.New("повтор объекта в манифесте")
		}
		want[name] = true
		size += a.Size
	}
	names, err := f.dir.Readdirnames(-1)
	if err != nil {
		return err
	}
	if size != m.Stats.Bytes || len(names) != len(want) {
		return errors.New("не совпадает состав или размер копии")
	}
	for _, name := range names {
		if !want[name] {
			return errors.New("лишний файл в копии")
		}
	}
	for name, sum := range sums {
		got, n, err := f.digest(ctx, name)
		if err != nil {
			return err
		}
		if name != "articles.txt" && n == 0 {
			return fmt.Errorf("пустой файл %s", name)
		}
		if (!creating || *sum != "") && got != *sum {
			return fmt.Errorf("не совпадает SHA-256 файла %s", name)
		}
		*sum = got
	}
	for _, a := range m.Objects {
		if _, err := archive.ReadBlobVerified(ctx, f, a); err != nil {
			return fmt.Errorf("проверка объекта копии: %w", err)
		}
	}
	return ctx.Err()
}

func Create(ctx context.Context, dir string, fill func(*Files) (Manifest, error)) (err error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	f, err := openDir(dir, true)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	m, err := fill(f)
	if err != nil {
		return err
	}
	if err := m.check(ctx, f, true, currentSchema); err != nil {
		return err
	}
	// Манифест публикуем без замены имени после синхронизации всего комплекта.
	const tmp = ".manifest.pending"
	h := sha256.New()
	if err := f.Write(tmp, func(w io.Writer) error { return json.NewEncoder(io.MultiWriter(w, h)).Encode(m) }); err != nil {
		return err
	}
	sum, _, err := f.digest(ctx, tmp)
	if err != nil || sum != hex.EncodeToString(h.Sum(nil)) {
		return errors.Join(err, store.ErrConflict)
	}
	if err := f.Write(manifestSum, func(w io.Writer) error { _, err := io.WriteString(w, sum+"\n"); return err }); err != nil {
		return err
	}
	if err := errors.Join(f.dir.Sync(), ctx.Err()); err != nil {
		return err
	}
	fd := int(f.dir.Fd())
	if err := unix.Linkat(fd, tmp, fd, manifestName, 0); err != nil {
		return err
	}
	if err := errors.Join(unix.Unlinkat(fd, tmp, 0), f.dir.Sync(), ctx.Err()); err != nil {
		return errors.Join(err, unix.Unlinkat(fd, manifestName, 0), f.dir.Sync())
	}
	return nil
}

func Verify(ctx context.Context, dir string) (Manifest, error) {
	return verifyDir(ctx, dir, currentSchema)
}

func VerifyLegacy(ctx context.Context, dir string) (Manifest, error) {
	return verifyDir(ctx, dir, legacySchema)
}

func verifyDir(ctx context.Context, dir string, acceptSchema func(int) bool) (m Manifest, err error) {
	if err := ctx.Err(); err != nil {
		return Manifest{}, err
	}
	f, err := Open(dir)
	if err != nil {
		return Manifest{}, err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	return f.verify(ctx, acceptSchema)
}

func (f *Files) verify(ctx context.Context, acceptSchema func(int) bool) (m Manifest, err error) {
	r, err := f.Read(manifestName)
	if err != nil {
		return Manifest{}, err
	}
	h := sha256.New()
	decoder := json.NewDecoder(io.TeeReader(contextReader{ctx, r}, h))
	decoder.DisallowUnknownFields()
	if err = decoder.Decode(&m); err == nil {
		if _, tail := decoder.Token(); tail != io.EOF {
			err = errors.Join(errors.New("лишние данные в манифесте"), tail)
		}
	}
	if err = errors.Join(err, r.Close()); err != nil {
		return Manifest{}, err
	}
	sidecar, err := f.Read(manifestSum)
	if err != nil {
		return Manifest{}, err
	}
	sum, err := io.ReadAll(io.LimitReader(sidecar, 66))
	if err = errors.Join(err, sidecar.Close()); err != nil || string(sum) != hex.EncodeToString(h.Sum(nil))+"\n" {
		return Manifest{}, errors.Join(err, store.ErrConflict)
	}
	if err := m.check(ctx, f, false, acceptSchema); err != nil {
		return Manifest{}, err
	}
	return m, nil
}
