package store

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func physicalTemp(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func rootOK(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestPublishExportWithoutLocalLibrary(t *testing.T) {
	dir := filepath.Join(physicalTemp(t), "backup")
	rootOK(t, os.Mkdir(dir, 0700))
	path := filepath.Join(dir, "feeds.json")
	write := func(w io.Writer) error { _, err := io.WriteString(w, "test"); return err }
	rootOK(t, PublishExport(t.Context(), path, write))
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("права экспорта", err)
	}
	link := filepath.Join(dir, "link")
	rootOK(t, os.Symlink(path, link))
	for _, p := range []string{path, link} {
		if err := PublishExport(t.Context(), p, write); !errors.Is(err, os.ErrExist) {
			t.Fatal("замена чужого файла", err)
		}
	}
	if err := PublishExport(t.Context(), path+".partial", func(io.Writer) error { return syscall.ENOSPC }); !errors.Is(err, syscall.ENOSPC) {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 2 {
		t.Fatal("остались временные файлы", err)
	}
}

func TestPublishExportRejectsUnsafePath(t *testing.T) {
	parent := physicalTemp(t)
	t.Chdir(parent)
	dir := filepath.Join(parent, "backup")
	rootOK(t, os.Mkdir(dir, 0700))
	rootOK(t, os.Symlink(parent, filepath.Join(parent, "link")))
	reject := func(path string) {
		t.Helper()
		err := PublishExport(t.Context(), path, func(io.Writer) error {
			t.Errorf("начата запись по небезопасному пути %q", path)
			return ErrInvalid
		})
		if err == nil {
			t.Fatalf("принят небезопасный путь %q", path)
		}
	}
	reject("backup/result")
	reject(dir + "/../backup/result")
	reject(filepath.Join(parent, "link", "backup", "result"))
	rootOK(t, os.Chmod(dir, 0755))
	reject(filepath.Join(dir, "result"))
}

func TestPublishExportInterrupted(t *testing.T) {
	backup := filepath.Join(physicalTemp(t), "backup")
	rootOK(t, os.Mkdir(backup, 0700))
	result := filepath.Join(backup, "result")
	for _, want := range []error{syscall.ENOSPC, context.Canceled} {
		ctx, cancel := context.WithCancel(t.Context())
		err := PublishExport(ctx, result, func(w io.Writer) error {
			if _, err := io.WriteString(w, "partial"); err != nil {
				return err
			}
			if want == context.Canceled {
				cancel()
				return nil
			}
			return syscall.ENOSPC
		})
		cancel()
		if !errors.Is(err, want) {
			t.Fatalf("got %v, want %v", err, want)
		}
		entries, err := os.ReadDir(backup)
		rootOK(t, err)
		if len(entries) != 0 {
			t.Fatalf("остались файлы: %v", entries)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var replaced string
	err := PublishExport(ctx, result, func(w io.Writer) error {
		entries, err := os.ReadDir(backup)
		rootOK(t, err)
		if len(entries) != 1 {
			t.Fatalf("ожидался один временный файл: %v", entries)
		}
		replaced = filepath.Join(backup, entries[0].Name())
		rootOK(t, os.Remove(replaced))
		rootOK(t, os.WriteFile(replaced, []byte("чужой"), 0600))
		cancel()
		return nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	data, err := os.ReadFile(replaced)
	rootOK(t, err)
	if string(data) != "чужой" {
		t.Fatal("затронут чужой файл")
	}
}
