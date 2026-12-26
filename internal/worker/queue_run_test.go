package worker

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jtprogru/afterlink/internal/store"
)

type twoJobQueue struct{ *publicationQueue }

func (q twoJobQueue) ClaimWork(ctx context.Context, ms int64) (store.Work, bool, error) {
	if q.published != q.claims {
		return store.Work{}, false, errors.New("новый захват до завершения предыдущего задания")
	}
	switch q.claims {
	case 0:
		q.transitionErr = fmt.Errorf("публикация: %w", store.ErrLease)
	case 1:
		q.transitionErr = nil
	default:
		return store.Work{}, false, io.ErrUnexpectedEOF
	}
	return q.publicationQueue.ClaimWork(ctx, ms)
}

func TestRunQueueContinuesAfterLeaseLoss(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := twoJobQueue{newPublicationQueue(t)}
		q.raw = []byte(page)
		start := time.Now()
		err := RunQueue(t.Context(), q, q.client)
		if !errors.Is(err, io.ErrUnexpectedEOF) || q.published != 2 || time.Since(start) != 0 {
			t.Fatal("очередь должна работать без пауз до системной ошибки", err, q.published, time.Since(start))
		}
	})
}

func TestRunQueueIdle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := newPublicationQueue(t)
		q.deferred = q.ms + 10_000
		const limit = 1500 * time.Millisecond
		ctx, cancel := context.WithTimeout(t.Context(), limit)
		defer cancel()
		start := time.Now()
		err := RunQueue(ctx, q, q.client)
		if err != nil || q.claims != 2 || time.Since(start) != limit {
			t.Fatal("ожидались повтор через секунду и остановка по отмене", err, q.claims, time.Since(start))
		}
	})
}

func TestRunQueueCancellation(t *testing.T) {
	q := newPublicationQueue(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	q.send = func(*http.Request) (*http.Response, error) {
		cancel()
		return nil, ctx.Err()
	}
	if err := RunQueue(ctx, q, q.client); err != nil || q.claims != 1 {
		t.Fatal("отмена во время работы", err, q.claims)
	}
	if err := RunQueue(ctx, q, q.client); err != nil || q.claims != 1 {
		t.Fatal("захват после отмены", err, q.claims)
	}
}
