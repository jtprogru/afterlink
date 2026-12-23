package article

import (
	"slices"
	"testing"
)

func TestImages(t *testing.T) {
	body := readerDocument(t, `<img src="https://habrastorage.org/files/example.png" srcset="https://example.test/other">
		<figure><img alt="нет"><img src="https://habrastorage.org/a?b=1&amp;c=2"></figure>
		<img src="https://habrastorage.org/files/example.png"><img src=""><source src="https://example.test/source">`)
	want := []string{"https://habrastorage.org/files/example.png", "https://habrastorage.org/a?b=1&c=2"}
	if got := Images(body); !slices.Equal(got, want) {
		t.Fatalf("Images: %v, want %v", got, want)
	}
	if _, err := Reader(body, nil); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(Images(body), want) {
		t.Fatal("reader changed source document")
	}
}

func TestImageHash(t *testing.T) {
	if got := ImageHash("https://habrastorage.org/files/example.png"); got != "39dd09bdda6b8f1c7743f88c5098fc756d21230e6e0a5b5abaea52e11e27f997" {
		t.Fatalf("ImageHash: %q", got)
	}
}
