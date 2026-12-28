package backup

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jtprogru/afterlink/internal/archive"
	"github.com/jtprogru/afterlink/internal/postgres"
	"github.com/jtprogru/afterlink/internal/store"
	"golang.org/x/sys/unix"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func privateDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	must(t, err)
	must(t, os.Chmod(dir, 0700))
	return dir
}

func text(s string) func(io.Writer) error {
	return func(w io.Writer) error {
		_, err := io.WriteString(w, s)
		return err
	}
}

func sample(t *testing.T, f *Files, empty bool) Manifest {
	t.Helper()
	m := Manifest{Library: strings.Repeat("a", 32), Schema: postgres.SchemaVersion, Build: "тест", Created: time.Now().UTC()}
	must(t, f.Write("postgres.dump", text("dump")))
	must(t, f.Write("feeds.json", text("{}")))
	if empty {
		must(t, f.Write("articles.txt", text("")))
		return m
	}
	must(t, f.Write("articles.txt", text("https://example.org/1\n")))
	data := []byte("<p>Статья</p>")
	a, err := archive.Describe("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "html", "manual", data)
	must(t, err)
	must(t, f.SaveObject(a, data))
	m.Objects = []store.Artifact{a}
	m.Stats = postgres.ArchiveStats{Objects: 1, Bytes: a.Size}
	m.Snapshots = 1
	return m
}

func TestCreateVerify(t *testing.T) {
	for _, empty := range []bool{false, true} {
		dir := filepath.Join(privateDir(t), "copy")
		fill := func(f *Files) (Manifest, error) { return sample(t, f, empty), nil }
		must(t, Create(t.Context(), dir, fill))
		if err := Create(t.Context(), dir, fill); !errors.Is(err, os.ErrExist) {
			t.Fatal("повтор в занятый каталог", err)
		}
		m, err := Verify(t.Context(), dir)
		must(t, err)
		if m.DumpSHA256 != fmt.Sprintf("%x", sha256.Sum256([]byte("dump"))) || m.FeedsSHA256 != fmt.Sprintf("%x", sha256.Sum256([]byte("{}"))) || empty != (len(m.Objects) == 0) {
			t.Fatal("неверный манифест", m)
		}
		if empty && m.ArticlesSHA256 != fmt.Sprintf("%x", sha256.Sum256(nil)) {
			t.Fatal("контрольная сумма пустой выгрузки")
		}
		info, err := os.Stat(dir)
		must(t, err)
		if info.Mode().Perm() != 0700 {
			t.Fatal(info.Mode())
		}
		entries, err := os.ReadDir(dir)
		must(t, err)
		if len(entries) != 5+len(m.Objects) {
			t.Fatal(entries)
		}
		for _, e := range entries {
			info, err := e.Info()
			must(t, err)
			if info.Mode() != 0600 {
				t.Fatal(e.Name(), info.Mode())
			}
		}
	}
}

func TestCreateIncomplete(t *testing.T) {
	for _, reason := range []string{"missing", "empty dump", "empty feeds", "extra", "damaged blob", "duplicate", "bytes", "wrong digest", "unreferenced", "schema", "legacy", "build", "cancel", "write"} {
		t.Run(reason, func(t *testing.T) {
			dir := filepath.Join(privateDir(t), "copy")
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			err := Create(ctx, dir, func(f *Files) (Manifest, error) {
				if reason == "write" {
					return Manifest{}, f.Write("postgres.dump", func(w io.Writer) error {
						must(t, text("partial")(w))
						return unix.ENOSPC
					})
				}
				m := sample(t, f, false)
				switch reason {
				case "missing":
					must(t, os.Remove(filepath.Join(dir, "articles.txt")))
				case "empty dump":
					must(t, os.Truncate(filepath.Join(dir, "postgres.dump"), 0))
				case "empty feeds":
					must(t, os.Truncate(filepath.Join(dir, "feeds.json"), 0))
				case "extra":
					must(t, f.Write("extra", text("test")))
				case "damaged blob":
					must(t, os.Truncate(filepath.Join(dir, fmt.Sprintf("%x.blob", sha256.Sum256([]byte(m.Objects[0].Key)))), 1))
				case "duplicate":
					m.Objects = append(m.Objects, m.Objects[0])
					m.Stats.Objects++
					m.Stats.Bytes *= 2
				case "wrong digest":
					m.ArticlesSHA256 = fmt.Sprintf("%x", sha256.Sum256([]byte("other")))
				case "bytes":
					m.Stats.Bytes++
				case "unreferenced":
					m.Stats.Unreferenced++
				case "schema":
					m.Schema++
				case "legacy":
					m.Schema = 10
				case "build":
					m.Build = ""
				case "cancel":
					cancel()
				}
				return m, nil
			})
			if err == nil || reason == "write" && !errors.Is(err, unix.ENOSPC) || reason == "cancel" && !errors.Is(err, context.Canceled) {
				t.Fatal("ожидалась ошибка", err)
			}
			if _, err := os.Lstat(filepath.Join(dir, "manifest.json")); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("опубликован неполный комплект", err)
			}
		})
	}
}

func rewriteManifest(t *testing.T, dir string, m Manifest) {
	t.Helper()
	data, err := json.Marshal(m)
	must(t, err)
	must(t, os.WriteFile(filepath.Join(dir, manifestName), data, 0600))
	must(t, os.WriteFile(filepath.Join(dir, manifestSum), fmt.Appendf(nil, "%x\n", sha256.Sum256(data)), 0600))
}

func TestLegacyBackup(t *testing.T) {
	ctx := t.Context()
	dir := filepath.Join(privateDir(t), "copy")
	must(t, Create(ctx, dir, func(f *Files) (Manifest, error) { return sample(t, f, false), nil }))
	m, err := Verify(ctx, dir)
	must(t, err)
	if m.Schema != 12 {
		t.Fatal("ожидалась схема 12", m.Schema)
	}
	// При отказе проверка должна закончиться до любого обращения к хранилищам.
	rejectUpgrade := func() {
		t.Helper()
		if _, err := VerifyLegacy(ctx, dir); err == nil {
			t.Fatal("verify-legacy принял неподходящий комплект")
		}
		if _, timing, err := Upgrade(ctx, dir, nil, nil); !errors.Is(err, errInvalid) || timing != (Timing{}) {
			t.Fatal("upgrade не отклонил комплект до подключения", timing, err)
		}
	}
	rejectUpgrade()
	for _, schema := range []int{9, 13, 10, 11} {
		m.Schema = schema
		rewriteManifest(t, dir, m)
		if _, err := Verify(ctx, dir); err == nil {
			t.Fatal("обычная проверка приняла схему", schema)
		}
		if _, _, err := Restore(ctx, dir, nil, nil); !errors.Is(err, errInvalid) {
			t.Fatal("обычное восстановление приняло схему", schema, err)
		}
		if schema == 9 || schema == 13 {
			rejectUpgrade()
			continue
		}
		legacy, err := VerifyLegacy(ctx, dir)
		must(t, err)
		if !reflect.DeepEqual(legacy, m) {
			t.Fatal("изменён манифест схемы", schema)
		}
		legacy.Library = strings.Repeat("z", 32)
		rewriteManifest(t, dir, legacy)
		rejectUpgrade()
		legacy = m
		legacy.ArticlesSHA256 = m.FeedsSHA256
		rewriteManifest(t, dir, legacy)
		rejectUpgrade()
		legacy = m
		legacy.FeedsSHA256 = m.ArticlesSHA256
		rewriteManifest(t, dir, legacy)
		rejectUpgrade()
	}
	rewriteManifest(t, dir, m)
	must(t, os.Truncate(filepath.Join(dir, blobName(m.Objects[0].Key)), 1))
	rejectUpgrade()
}

func TestVerifyDamaged(t *testing.T) {
	for _, name := range []string{"postgres.dump", "articles.txt", "feeds.json", "manifest.json", "manifest.sha256", "schema", "counter", "blob", "stats", "extra", "missing", "trailing"} {
		t.Run(name, func(t *testing.T) {
			dir := filepath.Join(privateDir(t), "copy")
			must(t, Create(t.Context(), dir, func(f *Files) (Manifest, error) { return sample(t, f, false), nil }))
			m, err := Verify(t.Context(), dir)
			must(t, err)
			switch name {
			case "missing":
				must(t, os.Remove(filepath.Join(dir, "articles.txt")))
			case "trailing":
				file, err := os.OpenFile(filepath.Join(dir, "manifest.json"), os.O_WRONLY|os.O_APPEND, 0)
				must(t, err)
				must(t, text("{}")(file))
				must(t, file.Close())
			case "schema":
				// Исправный комплект другой версии, не ошибка контрольной суммы.
				m.Schema++
				rewriteManifest(t, dir, m)
			case "counter":
				m.Unfinished++
				data, err := json.Marshal(m)
				must(t, err)
				must(t, os.WriteFile(filepath.Join(dir, "manifest.json"), append(data, '\n'), 0600))
			case "stats":
				m.Stats.Objects++
				data, err := json.Marshal(m)
				must(t, err)
				must(t, os.WriteFile(filepath.Join(dir, "manifest.json"), data, 0600))
			default:
				if name == "blob" {
					name = fmt.Sprintf("%x.blob", sha256.Sum256([]byte(m.Objects[0].Key)))
				}
				must(t, os.WriteFile(filepath.Join(dir, name), []byte("broken"), 0600))
			}
			if _, err := Verify(t.Context(), dir); err == nil {
				t.Fatal("повреждение не замечено")
			}
		})
	}
}

func TestFilesSecurity(t *testing.T) {
	parent := privateDir(t)
	dir := filepath.Join(parent, "copy")
	must(t, os.Mkdir(dir, 0700))
	must(t, os.Symlink(dir, filepath.Join(parent, "link")))
	must(t, os.Mkdir(filepath.Join(parent, "public"), 0755))
	must(t, os.Chmod(filepath.Join(parent, "public"), 0755))
	for _, path := range []string{"relative", parent + "/./copy2", parent + "/link/new", parent + "/public/new", dir} {
		if err := Create(t.Context(), path, func(*Files) (Manifest, error) {
			t.Fatal("небезопасный путь", path)
			return Manifest{}, nil
		}); err == nil {
			t.Fatal(path)
		}
	}
	f, err := Open(dir)
	must(t, err)
	defer func() { must(t, f.Close()) }()
	must(t, f.Write("file", text("initial")))
	if err := f.Write("file", text("rewrite")); !errors.Is(err, os.ErrExist) {
		t.Fatal("перезапись", err)
	}
	got, err := f.Digest("file")
	must(t, err)
	if got != fmt.Sprintf("%x", sha256.Sum256([]byte("initial"))) {
		t.Fatal(got)
	}
	for _, name := range []string{"../outside", dir + "/absolute", "./alias", "manifest.json"} {
		if err := f.Write(name, text("test")); err == nil {
			t.Fatal(name)
		}
	}
	must(t, os.Symlink("file", dir+"/link"))
	must(t, unix.Mkfifo(dir+"/fifo", 0600))
	must(t, os.WriteFile(dir+"/public", nil, 0600))
	must(t, os.Chmod(dir+"/public", 0644))
	for _, name := range []string{"link", "fifo", "public", "./file", dir + "/file", ".", "..", "hard"} {
		if name == "hard" {
			must(t, os.Link(dir+"/file", dir+"/hard"))
		}
		if file, err := f.Read(name); err == nil {
			must(t, file.Close())
			t.Fatal("небезопасный файл", name)
		}
	}
	if r, err := f.Open(t.Context(), "missing"); r != nil || !errors.Is(err, os.ErrNotExist) {
		t.Fatal("отсутствующий объект", r, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := f.Open(ctx, "missing"); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := Verify(ctx, dir); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
