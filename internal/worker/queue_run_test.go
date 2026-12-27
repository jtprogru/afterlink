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
		err := RunQueue(q.ctx, q, q.client)
		events := q.events(t, "job.finished")
		if len(events) != 2 || events[0]["outcome"] != "lease_lost" || events[0]["snapshot_id"] != nil || events[1]["outcome"] != "published" || events[1]["snapshot_id"] != 42.0 {
			t.Fatal(events)
		}
		if summary := q.summary(t); summary["queue_checks"] != 2.0 || summary["claimed"] != 2.0 || summary["published"] != 1.0 || summary["failed"] != 0.0 {
			t.Fatal(summary)
		}
		if !errors.Is(err, io.ErrUnexpectedEOF) || q.published != 2 || time.Since(start) != 0 {
			t.Fatal("очередь должна работать без пауз до системной ошибки", err, q.published, time.Since(start))
		}
	})
}

func TestRunQueueIdle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := newPublicationQueue(t)
		start := time.Now()
		q.client.Now = func() time.Time {
			at := start.Add(2 * time.Since(start))
			q.ms = at.UnixMilli()
			return at
		}
		q.deferred = start.Add(2 * time.Minute).UnixMilli()
		const limit = 30*time.Second + 500*time.Millisecond
		ctx, cancel := context.WithTimeout(q.ctx, limit)
		defer cancel()
		err := RunQueue(ctx, q, q.client)
		if events := q.events(t, "queue.idle"); len(events) != 2 || events[0]["level"] != "DEBUG" || len(q.events(t, "job.claimed")) != 0 {
			t.Fatal(q.log.String())
		}
		if summary := q.summary(t); summary["queue_checks"] != 31.0 || summary["claimed"] != 0.0 || summary["last_queue_check_at"] != deadline(q.ms) {
			t.Fatal(summary)
		}
		if err != nil || q.claims != 31 || time.Since(start) != limit {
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
