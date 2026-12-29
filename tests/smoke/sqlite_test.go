//go:build smoke && sqlitesmoke && !pgapp

package smoke

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

const empty = "articles=0 snapshots=0 jobs=0 batches=0 schedules=0 sources=0 subscriptions=0 feeds=0 discoveries=0 checks=0 attempts=0 queued=0 running=0 retry_wait=0 succeeded=0 failed=0 cancelled=0"

func (s *installation) command(ctx context.Context, name string, flags ...string) *exec.Cmd {
	args := strings.Fields(name)
	if !strings.HasPrefix(name, "--") {
		args = append(args, "--data-dir", s.dir)
	}
	return s.process(ctx, s.bin, append(args, flags...)...)
}

func TestClosedServiceLog(t *testing.T) {
	s := newInstallation(t)
	s.cli(0, "init")
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := s.command(ctx, "worker")
	reader, writer, err := os.Pipe()
	check(t, err)
	check(t, reader.Close())
	cmd.Stdout = writer
	var diag bytes.Buffer
	cmd.Stderr = &diag
	check(t, cmd.Start())
	check(t, writer.Close())
	defer func() {
		if cmd.ProcessState == nil {
			cancel()
			_ = cmd.Wait()
		}
	}()
	for strings.HasSuffix(s.status(empty), "heartbeat_ms=0") {
		if ctx.Err() != nil {
			t.Fatal("закрытый stdout остановил обработчик")
		}
		time.Sleep(50 * time.Millisecond)
	}
	check(t, cmd.Process.Signal(syscall.SIGTERM))
	check(t, cmd.Wait())
	if diag.Len() != 0 {
		t.Fatal("журнал перенаправлен в stderr")
	}
}

func TestWorker(t *testing.T) {
	s := newInstallation(t)
	s.cli(0, "init")
	s.status(empty + " heartbeat_ms=0")
	ctx, cancel := context.WithTimeout(t.Context(), 18*time.Second)
	defer cancel()
	cmd := s.command(ctx, "worker")
	var logs bytes.Buffer
	cmd.Stdout, cmd.Stderr = &logs, &logs
	check(t, cmd.Start())
	defer func() {
		if cmd.ProcessState == nil {
			cancel()
			_ = cmd.Wait()
		}
		if t.Failed() {
			t.Log(logs.String())
		}
	}()
	var first string
	for deadline := time.Now().Add(10 * time.Second); ; {
		_, heartbeat, ok := strings.Cut(s.status(empty), "heartbeat_ms=")
		if ok && heartbeat != "0" {
			if first != "" && heartbeat != first {
				break
			}
			first = heartbeat
		}
		if time.Now().After(deadline) {
			t.Fatal("worker не обновил heartbeat")
		}
		time.Sleep(100 * time.Millisecond)
	}
	check(t, cmd.Process.Signal(syscall.SIGTERM))
	check(t, cmd.Wait())
	contains(t, logs.String(), "event=worker.ready", "event=consumer.started", "event=consumer.stopped", "event=service.stopped")
	if strings.Contains(logs.String(), "Afterlink: http://") {
		t.Fatal("worker запустил веб-сервер")
	}
	s.status(empty + " lease_until_ms=0")
}

func TestShutdownWithBrowserPreconnect(t *testing.T) {
	s := newInstallation(t)
	s.cli(0, "init")
	s.preconnect()
}

func TestEmptySearch(t *testing.T) {
	s := newInstallation(t)
	s.cli(0, "init")
	s.cli(0, "search rebuild")
	contains(t, s.cli(0, "search status"), "FTS5 доступен", "документов: 0;")
	s.status(empty)
	nonemptyFile(t, filepath.Join(s.dir, "search.sqlite3"))
}

func TestAfterlinkBinary(t *testing.T) {
	s := newInstallation(t)
	if s.cli(0, "--version") == "" || strings.Contains(s.cli(0, "--help"), "import") {
		t.Fatal("пустая версия или устаревшая команда в справке")
	}
	contains(t, s.cli(2, "import"), "неизвестная команда")
	contains(t, s.cli(1, "status"), "не удалось открыть библиотеку")
	absent(t, s.dir)
	s.cli(0, "init")
	s.status(empty + " heartbeat_ms=0 lease_until_ms=0")
	nonemptyFile(t, filepath.Join(s.dir, "afterlink.sqlite3"))
	files, err := os.ReadDir(filepath.Join(s.dir, "objects"))
	check(t, err)
	if len(files) != 0 {
		t.Fatal("после init хранилище не пусто")
	}
	index := filepath.Join(s.dir, "search.sqlite3")
	absent(t, index)
	contains(t, s.cli(1, "init"), "не удалось создать библиотеку")
	s.cli(0, "verify")
	contains(t, s.cli(0, "schedule-once"), "disabled")
	s.cli(0, "work-once")
	s.cli(0, "feeds poll")

	stop := s.serve()
	s.pages()
	form := s.invalidLink()
	s.status(empty)
	s.addLinks(form)
	s.status("articles=1 snapshots=0 jobs=0 checks=0 attempts=0")
	page := s.get(card)
	contains(t, page.body, original)
	raw, err := os.ReadFile("testdata/article42.html")
	check(t, err)
	s.upload(page.body, raw)
	queued := s.status("queued=1 jobs=1 attempts=0")
	contains(t, s.cli(1, "serve", "--port", s.port, "--worker"), "не удалось занять локальный порт")
	if s.status("queued=1") != queued {
		t.Fatal("при занятом порте изменились счётчики или heartbeat исполнителя")
	}
	stop(os.Interrupt)

	s.cli(0, "work-once")
	s.cli(0, "verify")
	s.status("articles=1 jobs=1 succeeded=1 checks=0 attempts=0")
	absent(t, index)
	s.cli(0, "search rebuild")
	contains(t, s.cli(0, "search status"), "FTS5 доступен", "документов: 1;")
	s.cli(0, "search update")
	stop = s.serve("--worker")
	oldBlock, oldSnapshot := s.readAndRebuild(raw)
	for deadline := time.Now().Add(10 * time.Second); ; {
		// Публикация фиксируется до уведомления поискового индекса.
		status := s.cli(0, "status")
		if slices.Contains(strings.Fields(status), "succeeded=2") && strings.Contains(status, "расхождений с каталогом: 0.") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("пересборка или обновление индекса не завершились: %s", status)
		}
		time.Sleep(100 * time.Millisecond)
	}
	stop(syscall.SIGTERM)

	stop = s.serve()
	s.status("articles=1 jobs=2 succeeded=2 checks=0 attempts=0")
	s.checkHistory(oldBlock, oldSnapshot)
	files, err = os.ReadDir(filepath.Join(s.dir, "objects", articleID))
	check(t, err)
	htmlFiles := 0
	for _, f := range files {
		if filepath.Ext(f.Name()) == ".html" {
			htmlFiles++
		}
	}
	if htmlFiles != 1 || s.get(card+"/files/html").body != string(raw) {
		t.Fatal("ожидался один общий HTML")
	}
	stop(os.Interrupt)
	s.exportArticle()
}

func TestEmptyExport(t *testing.T) {
	s := newInstallation(t)
	s.cli(0, "init")
	for name, want := range map[string]string{"articles": "", "feeds": "{\"version\":1,\"feeds\":[]}\n"} {
		path := filepath.Join(s.cwd, name)
		s.cli(0, "export "+name, "--output", path)
		s.cli(1, "export "+name, "--output", path)
		data, err := os.ReadFile(path)
		check(t, err)
		if string(data) != want {
			t.Fatalf("%s: %q", name, data)
		}
	}
	s.status(empty + " heartbeat_ms=0")
}

func absent(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("%s не должен существовать: %v", path, err)
	}
}

func nonemptyFile(t *testing.T, path string) {
	t.Helper()
	f, err := os.Lstat(path)
	check(t, err)
	if !f.Mode().IsRegular() || f.Size() == 0 {
		t.Fatalf("%s: ожидался непустой файл", path)
	}
}
