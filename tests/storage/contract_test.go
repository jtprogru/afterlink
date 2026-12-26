//go:build storage

package storage_test

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"testing"

	"github.com/jtprogru/afterlink/internal/archive"
	"github.com/jtprogru/afterlink/internal/rustfs"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

func TestRustFS(t *testing.T) {
	ctx := t.Context()
	id, name := os.Getenv("PROBE_ARTICLE"), os.Getenv("PROBE_NAME")
	a := store.Artifact{ArticleID: source.ArticleID(id), Kind: "md", Key: "objects/" + id + "/" + name + ".md"}
	if len(id) != 64 || len(name) != 32 || os.Getenv("AWS_ENDPOINT_URL_S3") != "http://127.0.0.1:19000" || os.Getenv("S3_BUCKET") != "afterlink-test" {
		t.Fatal("выполните make docker-storage-contract")
	}
	c, err := rustfs.New(os.Getenv("AWS_ENDPOINT_URL_S3"), os.Getenv("S3_BUCKET"), os.Getenv("AWS_ACCESS_KEY_ID"), os.Getenv("AWS_SECRET_ACCESS_KEY"))
	if err != nil {
		t.Fatal(err)
	}
	if empty, err := c.Empty(ctx); err != nil || !empty {
		t.Fatal("для проверки нужен пустой бакет стенда", err)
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
	if empty, err := c.Empty(ctx); err != nil || empty {
		t.Fatal("не обнаружен объект", err)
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
