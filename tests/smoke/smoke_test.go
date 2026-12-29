//go:build smoke

package smoke

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

func (s *installation) command(ctx context.Context, name string, flags ...string) *exec.Cmd {
	args := append(strings.Fields(name), flags...)
	if s.scenario == "binary" {
		return s.process(ctx, s.bin, args...)
	}
	bin := os.Getenv("AFTERLINK_SMOKE_BIN")
	if !filepath.IsAbs(bin) || bin == s.bin {
		s.t.Fatal("нужен отдельный тестовый процесс: make smoke")
	}
	fixture, err := filepath.Abs("testdata/article42.html")
	check(s.t, err)
	return s.process(ctx, bin, append([]string{"smoke", s.scenario, fixture}, args...)...)
}

func TestAfterlinkBinary(t *testing.T) {
	s := newInstallation(t)
	s.scenario = "binary"
	contains(t, s.cli(0, "--version"), "afterlink ")
	help := s.cli(0, "--help")
	contains(t, help, "serve", "worker", "--version", "PostgreSQL", "RustFS")
	if strings.Contains(help, "import") {
		t.Fatal("устаревшая команда в справке")
	}
	contains(t, s.cli(2, "import"), "неизвестная команда")
	contains(t, s.cli(2, "status", "--data-dir=/old"), "--data-dir", "PostgreSQL")
	contains(t, s.cli(2, "serve", "--unknown"), "неверные параметры")

	s.scenario = "intake"
	s.status("articles=0 snapshots=0 jobs=0")
	contains(t, s.cli(0, "verify"), "objects=0 bytes=0 reserved=0 unreferenced=0")
	contains(t, s.cli(0, "schedule-once", "--at", "1970-01-01T00:02:40Z"), "disabled")
	contains(t, s.cli(0, "work-once"), "claimed=false")
	contains(t, s.cli(0, "feeds poll"), "Лент: 0; ошибок: 0")
	stop := s.serve()
	s.pages()
	s.addLinks(s.invalidLink())
	page := s.get(card)
	contains(t, page.body, original, "Уже в библиотеке")
	raw, err := os.ReadFile("testdata/article42.html")
	check(t, err)
	s.upload(page.body, raw)
	contains(t, s.cli(1, "serve", "--port", s.port, "--worker"), "не удалось занять локальный порт")
	stop(os.Interrupt)

	// Новые процессы получают готовые ответы, не читают состояние предыдущего.
	s.scenario = "saved"
	contains(t, s.cli(0, "search rebuild"), "rebuilt=1")
	contains(t, s.cli(0, "search status"), "markdown=1 indexed=1 lag=0")
	contains(t, s.cli(0, "search update"), "delivered=0")
	stop = s.serve("--worker")
	oldBlock, oldSnapshot := s.readAndRebuild(raw)
	stop(syscall.SIGTERM)

	s.scenario = "claimed"
	contains(t, s.cli(0, "work-once"), "claimed=true")
	s.scenario = "rebuilt"
	stop = s.serve()
	s.checkHistory(oldBlock, oldSnapshot)
	if s.get(card+"/files/html").body != string(raw) {
		t.Fatal("изменился HTML после пересборки")
	}
	stop(os.Interrupt)
	s.exportArticle()
}

func TestShutdownWithBrowserPreconnect(t *testing.T) {
	newInstallation(t).preconnect()
}

func TestEmptySearch(t *testing.T) {
	s := newInstallation(t)
	contains(t, s.cli(0, "search rebuild"), "rebuilt=0")
	contains(t, s.cli(0, "search status"), "markdown=0 indexed=0 lag=0")
	s.status("articles=0 snapshots=0 jobs=0")
}

func TestEmptyExport(t *testing.T) {
	s := newInstallation(t)
	for name, want := range map[string]string{"articles": "", "feeds": "{\"version\":2,\"feeds\":[],\"retired\":[]}\n"} {
		path := filepath.Join(s.cwd, name)
		contains(t, s.cli(0, "export "+name, "--output", path), name+"=0")
		s.cli(1, "export "+name, "--output", path)
		data, err := os.ReadFile(path)
		check(t, err)
		if string(data) != want {
			t.Fatalf("%s: %q", name, data)
		}
	}
	s.status("articles=0 snapshots=0 jobs=0")
}

func TestConcurrentProcesses(t *testing.T) {
	a, b := newInstallation(t), newInstallation(t)
	a.scenario = "claimed"
	if got := a.race(b, "work-once"); !slices.Equal(got, []string{"claimed=true", "claimed=false"}) {
		t.Fatal(got)
	}
	a.scenario, b.scenario = "early", "scheduled"
	if got := a.race(b, "schedule-once", "--at", "1970-01-01T00:02:40Z"); !slices.Equal(got, []string{"early", "scheduled"}) {
		t.Fatal(got)
	}
	const empty = "Лент: 0; ошибок: 0"
	if got := a.race(b, "feeds poll"); !slices.Equal(got, []string{empty, empty}) {
		t.Fatal(got)
	}
}

func TestWorker(t *testing.T)           { runWorker(t, false) }
func TestClosedServiceLog(t *testing.T) { runWorker(t, true) }

func runWorker(t *testing.T, closed bool) {
	t.Helper()
	s := newInstallation(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := s.command(ctx, "worker")
	var logs, diag bytes.Buffer
	cmd.Stdout, cmd.Stderr = &logs, &diag
	if closed {
		r, w, err := os.Pipe()
		check(t, err)
		check(t, r.Close())
		defer func() { check(t, w.Close()) }()
		cmd.Stdout = w
	}
	// Ждём двух реальных обращений RunQueue.
	reader, writer, err := os.Pipe()
	check(t, err)
	defer func() { check(t, reader.Close()) }()
	cmd.ExtraFiles = []*os.File{writer}
	check(t, cmd.Start())
	check(t, writer.Close())
	defer func() {
		if cmd.ProcessState == nil {
			cancel()
			_ = cmd.Wait()
		}
		if t.Failed() {
			t.Log(logs.String(), diag.String())
		}
	}()
	_, err = io.ReadFull(reader, make([]byte, 2))
	check(t, err)
	check(t, cmd.Process.Signal(syscall.SIGTERM))
	check(t, cmd.Wait())
	if diag.Len() != 0 || strings.Contains(logs.String(), "Afterlink: http://") {
		t.Fatal("worker запустил веб-сервер или записал журнал в stderr")
	}
	if !closed {
		contains(t, logs.String(), "event=worker.ready", "event=consumer.started", "event=consumer.stopped", "event=service.stopped")
	}
}
