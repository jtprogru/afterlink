package rustfs

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func testClient(t *testing.T, handler http.HandlerFunc) *Client {
	t.Helper()
	s := httptest.NewServer(handler)
	t.Cleanup(s.Close)
	c, err := New(s.URL, "afterlink-test", "test-id", "test-secret")
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestConditionalWrite(t *testing.T) {
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "PUT" || r.URL.Path != "/afterlink-test/objects/test" || r.Header.Get("If-None-Match") != "*" || !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 ") {
			t.Error("expected signed conditional PUT")
		}
		w.WriteHeader(412)
	})
	if err := c.PutIfAbsent(t.Context(), "objects/test", []byte("text")); !errors.Is(err, ErrExists) {
		t.Fatal(err)
	}
}

func TestReadFailure(t *testing.T) {
	for _, tc := range []struct {
		status int
		code   string
		want   error
	}{
		{404, "NoSuchKey", ErrNotFound}, {404, "NoSuchBucket", ErrUnavailable},
		{403, "AccessDenied", ErrDenied}, {503, "SlowDown", ErrUnavailable},
		{307, "TemporaryRedirect", ErrUnavailable},
	} {
		t.Run(tc.code, func(t *testing.T) {
			c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/afterlink-test/objects/test" {
					t.Error("followed redirect")
				}
				w.Header().Set("Location", "/other")
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, "<Error><Code>"+tc.code+"</Code><Message>private</Message></Error>")
			})
			if _, err := c.Open(t.Context(), "objects/test"); err != tc.want {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
		})
	}
}

func TestInterruptedHTTPRead(t *testing.T) {
	c := testClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "8")
		_, _ = io.WriteString(w, "abc")
	})
	r, err := c.Open(t.Context(), "objects/test")
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(r)
	if closeErr := r.Close(); !errors.Is(err, io.ErrUnexpectedEOF) || closeErr != nil || string(data) != "abc" {
		t.Fatal(string(data), err, closeErr)
	}
}

func TestEmptyRejectsIncompleteList(t *testing.T) {
	c := testClient(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "<ListBucketResult><Name>afterlink-test</Name></ListBucketResult>")
	})
	if empty, err := c.Empty(t.Context()); err != ErrUnavailable || empty {
		t.Fatal(empty, err)
	}
}

func TestLocalOnly(t *testing.T) {
	for _, endpoint := range []string{"http://example.org", "http://127.0.0.1:8080/path", "http://user@127.0.0.1:9000"} {
		if _, err := New(endpoint, "afterlink-test", "id", "secret"); err == nil {
			t.Fatalf("accepted %s", endpoint)
		}
	}
	c := testClient(t, func(http.ResponseWriter, *http.Request) { t.Error("unexpected request") })
	for _, key := range []string{"", "../test", "x/../y", "/a", "x//y", "x?token=secret"} {
		if _, err := c.Open(t.Context(), key); err == nil {
			t.Fatal(key)
		}
		if err := c.PutIfAbsent(t.Context(), key, []byte("x")); err == nil {
			t.Fatal(key)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := c.Open(ctx, "a"); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
