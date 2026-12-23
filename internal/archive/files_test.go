package archive

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
	"golang.org/x/sys/unix"
)

const testID source.ArticleID = "a23f9f9bad78e2ac1d59ee8a98e38c532b4811b7a6df73296e6944621bb22a52"

func tempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func put(t *testing.T, dir, kind, origin, text string) store.Artifact {
	t.Helper()
	a, err := Put(t.Context(), dir, testID, kind, origin, []byte(text))
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestImmutableFiles(t *testing.T) {
	dir := tempDir(t)
	if err := os.Mkdir(filepath.Join(dir, "objects"), 0700); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	a := put(t, dir, "md", "", "# текст")
	if b := put(t, dir, "md", "", "# текст"); a.Key == b.Key || a.SHA256 != b.SHA256 {
		t.Fatal("повторное имя или разные хеши")
	}
	path := filepath.Join(dir, a.Key)
	info, err := os.Stat(path)
	if err != nil || info.Mode() != 0600 || info.Size() != a.Size {
		t.Fatal(info, err)
	}
	folder, err := os.Open(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := folder.Close(); err != nil {
			t.Error(err)
		}
	})
	if err := publish(int(folder.Fd()), filepath.Base(path), []byte("замена")); !errors.Is(err, os.ErrExist) {
		t.Fatal("повтор имени", err)
	}
	entries, err := folder.ReadDir(-1)
	if err != nil || len(entries) != 2 {
		t.Fatal("временный файл", entries, err)
	}
	if data, err := ReadVerified(ctx, dir, a); err != nil || string(data) != "# текст" {
		t.Fatal(string(data), err)
	}
	for _, key := range []string{"/" + a.Key, "objects/../" + a.Key, a.Key + "\x00", strings.Replace(a.Key, string(testID), strings.Repeat("a", 64), 1), a.Key + ".img"} {
		bad := a
		bad.Key = key
		if data, err := ReadVerified(ctx, dir, bad); data != nil || err == nil {
			t.Fatal("принят ключ", key)
		}
	}
	for _, data := range [][]byte{nil, bytes.Repeat([]byte("!"), int(a.Size)), []byte("слишком длинный")} {
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		if got, err := ReadVerified(ctx, dir, a); err == nil || got != nil {
			t.Fatal("выданы изменённые байты", got)
		}
	}
}

func TestImmutableNoLinks(t *testing.T) {
	for _, target := range []string{"root", "objects", "article", "file", "hardlink", "fifo", "directory"} {
		t.Run(target, func(t *testing.T) {
			dir := filepath.Join(tempDir(t), "root")
			if err := os.MkdirAll(filepath.Join(dir, "objects"), 0700); err != nil {
				t.Fatal(err)
			}
			a := put(t, dir, "html", "auto", "<p>текст</p>")
			path := filepath.Join(dir, a.Key)
			switch target {
			case "root":
				path = dir
			case "objects":
				path = filepath.Join(dir, "objects")
			case "article":
				path = filepath.Dir(path)
			}
			if err := os.Rename(path, path+"-saved"); err != nil {
				t.Fatal(err)
			}
			var err error
			switch target {
			case "fifo":
				err = unix.Mkfifo(path, 0600)
			case "directory":
				err = os.Mkdir(path, 0700)
			case "hardlink":
				err = os.Link(path+"-saved", path)
			default:
				err = os.Symlink(path+"-saved", path)
			}
			if err != nil {
				t.Fatal(err)
			}
			if got, err := ReadVerified(t.Context(), dir, a); err == nil || got != nil {
				t.Fatal("небезопасное чтение", got)
			}
			if target == "root" || target == "objects" || target == "article" {
				if _, err := Put(t.Context(), dir, testID, "md", "", []byte("замена")); err == nil {
					t.Fatal("запись по ссылке")
				}
			}
		})
	}
}

func TestImmutableInvalidInput(t *testing.T) {
	dir := tempDir(t)
	if err := os.Mkdir(filepath.Join(dir, "objects"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		id                 source.ArticleID
		kind, origin, data string
	}{
		{"..", "html", "auto", "x"}, {testID, "../html", "auto", "x"}, {testID, "html", "", "x"},
		{testID, "md", "manual", "x"}, {testID, "html", "manual", "\xff"}, {testID, "md", "", " "},
		{testID, "md", "", ""}, {testID, "img", "", "<svg/>"}, {testID, "html", "auto", strings.Repeat("x", 8<<20+1)},
	} {
		if _, err := Put(t.Context(), dir, tc.id, tc.kind, tc.origin, []byte(tc.data)); err == nil {
			t.Fatal("принят неверный файл", tc.kind)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := Put(ctx, dir, testID, "md", "", []byte("пример")); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if files, err := os.ReadDir(filepath.Join(dir, "objects")); err != nil || len(files) != 0 {
		t.Fatal(files, err)
	}
}
