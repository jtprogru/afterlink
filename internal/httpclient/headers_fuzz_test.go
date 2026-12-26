package httpclient

import (
	"net/http"
	"strings"
	"testing"
)

func FuzzHTTPHeaders(f *testing.F) {
	for _, s := range []string{"60", `W/"tag"`, "Thu, 01 Jan 1970 00:02:40 GMT", `"plain"`, "\r\nX-Header: test", strings.Repeat("9", 40)} {
		f.Add(s)
	}
	c := Client{Policy: DefaultPolicy(), Random: func(lo, hi int64) int64 { return lo }}
	f.Fuzz(func(t *testing.T, s string) {
		if len(s) > 8192 {
			return
		}
		if deadline := c.retryAt(100000, 1, s); deadline < 105000 {
			t.Fatalf("deadline below local backoff: %d", deadline)
		}
		hdr := make(http.Header)
		hdr.Set("ETag", s)
		hdr.Set("Last-Modified", s)
		out := make(http.Header)
		CopyValidators(out, hdr, "ETag", "Last-Modified")
		for k, v := range out {
			if len(v) != 1 || v[0] != s || strings.ContainsAny(s, "\r\n\x00") {
				t.Fatalf("invalid %s passed through", k)
			}
		}
	})
}
