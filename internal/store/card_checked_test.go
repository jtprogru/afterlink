package store

import (
	"errors"
	"testing"

	"github.com/jtprogru/afterlink/internal/source"
)

func TestEnqueueCheckedCard(t *testing.T) {
	s, id := jobStore(t)
	ctx := t.Context()
	enqueue := func(mode string, expected int64) error {
		return s.EnqueueCheckedCard(ctx, id, mode, 0, expected, nil, 2)
	}
	jobOK(t, enqueue("process", 0))
	if err := enqueue("process", 0); !errors.Is(err, ErrConflict) {
		t.Fatalf("занятая карточка: %v", err)
	}
	j := jobClaim(t, s, 3, 1)
	meta := source.Metadata{Title: "Статья"}
	jobOK(t, s.Checkpoint(ctx, &j, jobArtifact(id, "html", "auto"), meta, jobNow(4)))
	jobOK(t, s.Publish(ctx, j, jobArtifact(id, "md", ""), meta, "", jobNow(5)))
	for _, version := range []int64{0, 1} {
		if err := enqueue("refresh", version); !errors.Is(err, ErrConflict) {
			t.Fatalf("устаревшая версия %d: %v", version, err)
		}
	}
	if err := enqueue("process", 2); !errors.Is(err, ErrConflict) {
		t.Fatalf("готовая копия: %v", err)
	}
	jobAssert(t, s, `SELECT count(*)=1 FROM jobs`)
	jobOK(t, enqueue("refresh", 2))
}
