package rustfs

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jtprogru/afterlink/internal/source"
)

func TestDeleteArticleObject(t *testing.T) {
	id := source.ArticleID(strings.Repeat("a1", 32))
	type reply struct {
		status int
		code   string
	}
	deleted, missing := reply{204, ""}, reply{404, "NoSuchKey"}
	for _, tc := range []struct {
		name, kind   string
		delete, read reply
		want         error
	}{
		{"deleted", "md", deleted, missing, nil},
		{"already absent", "html", missing, missing, nil},
		{"image", "img", deleted, missing, nil},
		{"unexpected success", "md", reply{200, ""}, reply{}, ErrUnavailable},
		{"missing bucket", "md", reply{404, "NoSuchBucket"}, reply{}, ErrUnavailable},
		{"bare 404", "md", reply{404, ""}, reply{}, ErrUnavailable},
		{"denied", "md", reply{403, "NoSuchKey"}, reply{}, ErrDenied},
		{"redirect", "md", reply{307, "TemporaryRedirect"}, reply{}, ErrUnavailable},
		{"transient", "md", reply{503, "SlowDown"}, reply{}, ErrUnavailable},
		{"still present", "md", deleted, reply{200, ""}, ErrUnavailable},
		{"unexpectedly present", "md", missing, reply{200, ""}, ErrUnavailable},
		{"read missing bucket", "md", deleted, reply{404, "NoSuchBucket"}, ErrUnavailable},
		{"read denied", "md", deleted, reply{403, "NoSuchKey"}, ErrDenied},
		{"read transient", "md", deleted, reply{503, "SlowDown"}, ErrUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			key := "objects/" + string(id) + "/" + strings.Repeat("b2", 16) + "." + tc.kind
			var calls atomic.Int32
			c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
				method, response := "DELETE", tc.delete
				if calls.Add(1) != 1 {
					method, response = "GET", tc.read
				}
				if response.status == 0 || r.Method != method || r.URL.Path != "/afterlink-test/"+key || !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 ") {
					t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
					w.WriteHeader(400)
					return
				}
				w.Header().Set("Location", "/other")
				w.WriteHeader(response.status)
				if response.code != "" {
					_, _ = io.WriteString(w, "<Error><Code>"+response.code+"</Code><Message>private</Message></Error>")
				}
			})
			if err := c.DeleteArticleObject(t.Context(), id, key); err != tc.want {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
			wantCalls := int32(1)
			if tc.read.status != 0 {
				wantCalls++
			}
			if calls.Load() != wantCalls {
				t.Fatalf("got %d requests, want %d", calls.Load(), wantCalls)
			}
		})
	}
}

func TestDeleteArticleObjectRejectsInvalidKey(t *testing.T) {
	c := testClient(t, func(http.ResponseWriter, *http.Request) { t.Error("unexpected request") })
	id := strings.Repeat("a", 64)
	prefix := "objects/" + id + "/"
	name := strings.Repeat("b", 32)
	key := prefix + name + ".md"
	for _, invalid := range []string{
		"", "afterlink-library", "objects/", prefix, prefix + name, "other/" + id + "/" + name + ".md",
		"objects/" + strings.Repeat("c", 64) + "/" + name + ".md", prefix + "../" + name + ".md",
		prefix + strings.ToUpper(name) + ".md", prefix + name[1:] + ".md", prefix + "b" + name + ".md",
		prefix + name + ".txt", prefix + name + ".MD", key + "/extra", key + "?versionId=x", key + "\n",
	} {
		if err := c.DeleteArticleObject(t.Context(), source.ArticleID(id), invalid); err != errInvalid {
			t.Errorf("key %q: %v", invalid, err)
		}
	}
	for _, invalid := range []string{"", id[1:], strings.ToUpper(id), strings.Repeat("g", 64)} {
		if err := c.DeleteArticleObject(t.Context(), source.ArticleID(invalid), "objects/"+invalid+"/"+name+".md"); err != errInvalid {
			t.Errorf("id %q: %v", invalid, err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := c.DeleteArticleObject(ctx, source.ArticleID(id), key); err != context.Canceled {
		t.Fatal(err)
	}
}
