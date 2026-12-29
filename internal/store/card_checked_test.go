//go:build slice && !pgapp

package store

import (
	"errors"
	"strings"
	"testing"

	"github.com/jtprogru/afterlink/internal/source"
)

func TestEnqueueCheckedCard(t *testing.T) {
	s, id := jobStore(t)
	ctx := t.Context()
	enqueue := func(mode string, expected int64) error {
		jobID, err := s.EnqueueCheckedCard(ctx, id, mode, 0, expected, nil, 2)
		if err == nil {
			jobAssert(t, s, `SELECT id=? FROM jobs WHERE state='queued'`, jobID)
		} else if jobID != 0 {
			t.Fatalf("при ошибке %v получен номер задания %d", err, jobID)
		}
		return err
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

func TestEnqueueCardCommitFailure(t *testing.T) {
	s, id := jobStore(t)
	_, err := s.Writer.Exec(`CREATE TEMP TABLE parents(id INTEGER PRIMARY KEY);
		CREATE TEMP TABLE children(id INTEGER REFERENCES parents(id) DEFERRABLE INITIALLY DEFERRED);
		CREATE TEMP TRIGGER fail_commit AFTER INSERT ON jobs BEGIN INSERT INTO children VALUES(1); END`)
	jobOK(t, err)
	jobID, err := s.EnqueueCard(t.Context(), id, "process", 0, 0, nil, 2)
	if err == nil || !strings.Contains(err.Error(), "FOREIGN KEY") || jobID != 0 {
		t.Fatalf("при отказе commit номер задания должен быть нулевым: %d, %v", jobID, err)
	}
	jobAssert(t, s, `SELECT count(*)=0 FROM jobs`)
}
