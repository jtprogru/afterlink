package source

import (
	"errors"
	"strings"
	"testing"
)

func TestExtractRejection(t *testing.T) {
	addr, err := Resolve("https://habr.com/ru/articles/42/")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		raw   string
		cause error
	}{
		{"plain", ErrHTML},
		{"<p>\xff", ErrHTML},
		{strings.Repeat("<div>", 150), ErrHTMLLimit},
		{`<p>Текст</p>`, ErrUnverifiedID},
		{`<article data-article-id="43">`, ErrMismatchedID},
		{`<article data-article-id="42">`, ErrNoContent},
	} {
		if _, err := Extract(t.Context(), addr, []byte(tc.raw)); !errors.Is(err, tc.cause) {
			t.Errorf("%q: %v, ожидалось %v", tc.raw, err, tc.cause)
		}
	}
}
