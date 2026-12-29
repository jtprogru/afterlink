//go:build slice

package postgres

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"testing"

	"github.com/jtprogru/afterlink/internal/archive"
	"github.com/jtprogru/afterlink/internal/rustfs"
	"github.com/jtprogru/afterlink/internal/source"
)

func TestRustFS(t *testing.T) {
	ctx := t.Context()
	conn, c := unusedSlice(t)
	addr, err := source.Resolve("https://habr.com/ru/articles/42/")
	if err != nil {
		t.Fatal(err)
	}
	a, err := archive.Describe(addr.ArticleID(), "md", "", []byte("Проверка условной записи"))
	if err != nil {
		t.Fatal(err)
	}
	if r, err := c.Open(ctx, a.Key); err != rustfs.ErrNotFound {
		if r != nil {
			_ = r.Close()
		}
		t.Fatal("missing:", err)
	}
	start := make(chan struct{})
	type result struct {
		data []byte
		err  error
	}
	results := make(chan result, 2)
	for _, data := range [][]byte{bytes.Repeat([]byte("A"), 8<<20), bytes.Repeat([]byte("B"), 8<<20)} {
		go func() { <-start; results <- result{data, c.PutIfAbsent(ctx, a.Key, data)} }()
	}
	close(start)
	winner, loser := <-results, <-results
	if winner.err != nil {
		winner, loser = loser, winner
	}
	if winner.err != nil || !errors.Is(loser.err, rustfs.ErrExists) {
		t.Fatalf("PUT: %v / %v", winner.err, loser.err)
	}
	if err := CheckUnused(ctx, conn, c); err == nil || err.Error() != "бакет RustFS не пуст" {
		t.Fatal("не обнаружен занятый бакет", err)
	}
	for _, data := range [][]byte{winner.data, loser.data} {
		if err := c.PutIfAbsent(ctx, a.Key, data); !errors.Is(err, rustfs.ErrExists) {
			t.Fatal("повтор:", err)
		}
	}
	a.Size = int64(len(winner.data))
	a.SHA256 = fmt.Sprintf("%x", sha256.Sum256(winner.data))
	got, err := archive.ReadBlobVerified(ctx, c, a)
	if err != nil || !bytes.Equal(got, winner.data) {
		t.Fatal("проверка байтов победителя", err)
	}
}
