package archive

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"strings"
	"testing"

	"github.com/jtprogru/afterlink/internal/store"
)

type stream struct {
	io.Reader
	key               string
	opens, closes     int
	openErr, closeErr error
	onOpen            func()
}

func (s *stream) Open(_ context.Context, key string) (io.ReadCloser, error) {
	s.opens++
	s.key = key
	if s.onOpen != nil {
		s.onOpen()
	}
	if s.openErr != nil {
		return nil, s.openErr
	}
	return s, nil
}

func (s *stream) Close() error {
	s.closes++
	return s.closeErr
}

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
			if !errors.Is(err, tc.want) || s.key != a.Key || s.opens != 1 || s.closes != 1 || (err != nil && got != nil) || (err == nil && string(got) != "abc") {
				t.Fatal(string(got), err, s)
			}
		})
	}
	r := strings.NewReader(strings.Repeat("z", 100))
	if _, err := ReadBlobVerified(t.Context(), &stream{Reader: r}, a); !errors.Is(err, store.ErrInvalid) || r.Len() != 96 {
		t.Fatal(err, r.Len())
	}
	a.Size = 32<<20 + 1
	s := &stream{Reader: r}
	if _, err := ReadBlobVerified(t.Context(), s, a); !errors.Is(err, store.ErrInvalid) || s.opens != 0 || s.closes != 0 || r.Len() != 96 {
		t.Fatal(err, s)
	}
}

func TestBlobReadFailures(t *testing.T) {
	a, err := Describe(testID, "html", "auto", []byte("<p>A</p>"))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name              string
		open, close, want error
		closes            int
	}{
		{"missing", fs.ErrNotExist, nil, fs.ErrNotExist, 0},
		{"close", nil, io.ErrClosedPipe, io.ErrClosedPipe, 1},
		{"cancelled", nil, nil, context.Canceled, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			s := &stream{Reader: strings.NewReader("<p>A</p>"), openErr: tc.open, closeErr: tc.close}
			if tc.want == context.Canceled {
				s.onOpen = cancel
			}
			data, err := ReadBlobVerified(ctx, s, a)
			if !errors.Is(err, tc.want) || data != nil || s.key != a.Key || s.opens != 1 || s.closes != tc.closes {
				t.Fatal(data, err, s)
			}
		})
	}
}
