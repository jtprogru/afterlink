//go:build smoke

package smoke

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

type installation struct {
	t                             *testing.T
	bin, cwd, dir, port, scenario string
	client                        http.Client
}

func newInstallation(t *testing.T) *installation {
	t.Helper()
	bin := os.Getenv("AFTERLINK_BIN")
	if !filepath.IsAbs(bin) {
		t.Fatal("AFTERLINK_BIN: нужен абсолютный путь к собранному бинарнику")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	check(t, err)
	cwd := filepath.Join(root, "empty")
	check(t, os.Mkdir(cwd, 0700))
	jar, err := cookiejar.New(nil)
	check(t, err)
	s := &installation{t: t, bin: bin, cwd: cwd, dir: filepath.Join(root, "new library"), scenario: "empty"}
	s.client = http.Client{
		Jar: jar, Timeout: 5 * time.Second, Transport: &http.Transport{},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	t.Cleanup(s.client.CloseIdleConnections)
	return s
}

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func (s *installation) process(ctx context.Context, bin string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = s.cwd
	cmd.Env = []string{"PATH=" + filepath.Join(s.cwd, "no-tools"), "HOME=" + s.cwd, "TMPDIR=" + s.cwd}
	return cmd
}

func (s *installation) cli(want int, name string, flags ...string) string {
	s.t.Helper()
	ctx, cancel := context.WithTimeout(s.t.Context(), 15*time.Second)
	defer cancel()
	cmd := s.command(ctx, name, flags...)
	out, err := cmd.CombinedOutput()
	if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != want || (want == 0 && err != nil) {
		s.t.Fatalf("%s: ожидался код %d, получено %v (%v): %s", name, want, cmd.ProcessState, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (s *installation) status(want string) string {
	s.t.Helper()
	counters, _, _ := strings.Cut(s.cli(0, "status"), "\n")
	got := strings.Fields(counters)
	for _, field := range strings.Fields(want) {
		if !slices.Contains(got, field) {
			s.t.Fatalf("status: нет %s в %v", field, got)
		}
	}
	return counters
}

func (s *installation) origin() string { return "http://127.0.0.1:" + s.port }

func (s *installation) serve(flags ...string) func(os.Signal) {
	t := s.t
	t.Helper()
	if s.port == "" {
		ln, err := net.Listen("tcp4", "127.0.0.1:0")
		check(t, err)
		s.port = strconv.Itoa(ln.Addr().(*net.TCPAddr).Port)
		check(t, ln.Close())
	}
	cmd := s.command(t.Context(), "serve", append([]string{"--port", s.port}, flags...)...)
	var logs bytes.Buffer
	cmd.Stdout, cmd.Stderr = &logs, &logs
	check(t, cmd.Start())
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
		if t.Failed() {
			t.Log(logs.String())
		}
	})
	for deadline := time.Now().Add(10 * time.Second); ; {
		conn, err := net.DialTimeout("tcp4", "127.0.0.1:"+s.port, time.Second)
		if err == nil {
			check(t, conn.Close())
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("serve: %v", err)
		}
		time.Sleep(25 * time.Millisecond)
	}
	s.health()
	return func(signal os.Signal) {
		t.Helper()
		s.client.CloseIdleConnections()
		check(t, cmd.Process.Signal(signal))
		timer := time.AfterFunc(8*time.Second, func() { _ = cmd.Process.Kill() })
		defer timer.Stop()
		check(t, cmd.Wait())
		ln, err := net.Listen("tcp4", "127.0.0.1:"+s.port)
		check(t, err)
		check(t, ln.Close())
	}
}

type response struct {
	header http.Header
	body   string
}

func (s *installation) request(path string, want int, contentType string, body io.Reader) response {
	t := s.t
	t.Helper()
	if !strings.HasPrefix(path, "/") || strings.HasPrefix(path, "//") {
		t.Fatalf("нелокальный путь: %q", path)
	}
	method := http.MethodGet
	if body != nil {
		method = http.MethodPost
	}
	req, err := http.NewRequestWithContext(t.Context(), method, s.origin()+path, body)
	check(t, err)
	if body != nil {
		req.Header.Set("Origin", s.origin())
		req.Header.Set("Content-Type", contentType)
	}
	r, err := s.client.Do(req)
	check(t, err)
	defer func() { check(t, r.Body.Close()) }()
	b, err := io.ReadAll(r.Body)
	check(t, err)
	if r.StatusCode != want {
		t.Fatalf("%s %s: получено %d вместо %d", method, path, r.StatusCode, want)
	}
	return response{r.Header, string(b)}
}

func (s *installation) get(path string) response {
	s.t.Helper()
	return s.request(path, 200, "", nil)
}

// Два самостоятельных процесса; свойства общей БД проверяет TestSlice.
func (s *installation) race(other *installation, name string, flags ...string) []string {
	t := s.t
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	a := s.command(ctx, name, flags...)
	b := other.command(ctx, name, flags...)
	var left, right strings.Builder
	a.Stdout = &left
	b.Stdout = &right
	check(t, a.Start())
	if err := b.Start(); err != nil {
		cancel()
		_ = a.Wait()
		t.Fatal(err)
	}
	errA, errB := a.Wait(), b.Wait()
	check(t, errA)
	check(t, errB)
	return []string{strings.TrimSpace(left.String()), strings.TrimSpace(right.String())}
}
