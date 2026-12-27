package main

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
)

func TestArguments(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "private-copy")
	t.Setenv("AFTERLINK_INSTALLATION", "")
	t.Setenv("PGDATABASE", "afterlink_test")
	t.Setenv("PGPASSWORD", "private-password")
	for _, tc := range []struct {
		args []string
		code int
	}{
		{nil, 2}, {[]string{"--help"}, 0}, {[]string{"create", dir}, 2}, {[]string{"create", "--dir", dir}, 2},
		{[]string{"restore", "--dir", dir}, 2}, {[]string{"verify", "--dir", "relative"}, 2},
		{[]string{"verify", "--dir", dir, "--offline"}, 2}, {[]string{"restore", "--dir", "/", "--offline"}, 2},
		{[]string{"verify", "--dir", dir}, 1}, {[]string{"create", "--dir", dir, "--offline"}, 1}, {[]string{"restore", "--dir", dir, "--offline"}, 1},
		{[]string{"verify-legacy", "--dir", dir}, 1}, {[]string{"verify-legacy", "--dir", dir, "--offline"}, 2},
		{[]string{"upgrade", "--dir", dir}, 2}, {[]string{"upgrade", "--dir", dir, "--offline"}, 1},
		{[]string{"upgrade", "--dir", "relative", "--offline"}, 2}, {[]string{"upgrade", "--dir", dir, "--force"}, 2},
	} {
		var out bytes.Buffer
		if code := run(t.Context(), tc.args, &out, &out); code != tc.code || strings.Contains(out.String(), "private-") {
			t.Fatalf("код %d, ожидался %d; длина ответа %d", code, tc.code, out.Len())
		}
	}
}
