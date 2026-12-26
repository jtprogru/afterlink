package archive

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/jtprogru/afterlink/internal/store"
)

type stream struct {
	io.Reader
	closed bool
}

func (s *stream) Open(context.Context, string) (io.ReadCloser, error) { return s, nil }
func (s *stream) Close() error                                        { s.closed = true; return nil }

type broken struct{}

func (broken) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }

func TestReadBlobVerified(t *testing.T) {
	a := store.Artifact{ArticleID: testID, Kind: "md", Key: "objects/" + string(testID) + "/" + strings.Repeat("a", 32) + ".md", Size: 3, SHA256: digest([]byte("abc"))}
	for _, tc := range []struct {
		name, body string
		end        io.Reader
		want       error
	}{
		{"ok", "abc", nil, nil}, {"different", "abb", nil, store.ErrInvalid}, {"short", "ab", nil, store.ErrInvalid},
		{"too long", "abcd", nil, store.ErrInvalid}, {"truncated after data", "abc", broken{}, io.ErrUnexpectedEOF},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var r io.Reader = strings.NewReader(tc.body)
			if tc.end != nil {
				r = io.MultiReader(r, tc.end)
			}
			s := &stream{Reader: r}
			got, err := ReadBlobVerified(t.Context(), s, a)
			if !errors.Is(err, tc.want) || !s.closed || (err != nil && got != nil) || (err == nil && string(got) != "abc") {
				t.Fatal(string(got), err, s.closed)
			}
		})
	}
	r := strings.NewReader(strings.Repeat("z", 100))
	if _, err := ReadBlobVerified(t.Context(), &stream{Reader: r}, a); !errors.Is(err, store.ErrInvalid) || r.Len() != 96 {
		t.Fatal(err, r.Len())
	}
	a.Size = 32<<20 + 1
	s := &stream{Reader: r}
	if _, err := ReadBlobVerified(t.Context(), s, a); !errors.Is(err, store.ErrInvalid) || s.closed || r.Len() != 96 {
		t.Fatal(err)
	}
}
