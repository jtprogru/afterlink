package worker

import (
	"context"
	"net/http"
	"testing"
	"testing/synctest"
	"time"
)

func TestRunIdleLog(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := newPublicationQueue(t)
		q.pageURL = genericURL
		q.client.Now = func() time.Time {
			at := time.Now()
			q.ms = at.UnixMilli()
			return at
		}
		q.blocked = time.Now().Add(4 * time.Minute).UnixMilli()
		ctx, cancel := context.WithTimeout(q.ctx, 120*time.Second+time.Millisecond)
		defer cancel()
		if err := RunQueue(ctx, q, q.client); err != nil {
			t.Fatal(err)
		}
		if q.claims != 122 || q.defers != 1 || q.deferred != q.blocked || q.requests+q.failures+q.published != 0 {
			t.Fatal("неверная обработка паузы", q.claims, q.defers, q.deferred)
		}
		e := q.finishedEvent(t, "waiting_gate", "INFO")
		if e["attempts_used"] != 0.0 || e["next_at"] != deadline(q.blocked) {
			t.Fatal("неверный срок паузы", e)
		}
		idle := q.events(t, "queue.idle")
		if len(idle) != 3 {
			t.Fatalf("ожидалась сводка раз в минуту, получено %d", len(idle))
		}
		for _, e := range idle {
			if e["component"] != "queue" || e["level"] != "DEBUG" || e["job_id"] != nil {
				t.Fatal("неверное событие простоя", e)
			}
		}
	})
}

func TestStoppedBatchLog(t *testing.T) {
	q := newPublicationQueue(t)
	q.send = func(*http.Request) (*http.Response, error) {
		q.cancelled = true
		return reply(503, "", ""), nil
	}
	q.once(t)
	e := q.finishedEvent(t, "cancelled", "INFO")
	if e["batch_id"] != 9.0 || e["job_id"] != 7.0 || e["attempts_used"] != 1.0 || e["next_at"] != nil ||
		q.defers != 1 || q.deferredCheck == nil || q.deferredCheck.Message != "HTTP 503" || q.deferred != 0 || q.failures+q.published != 0 {
		t.Fatal("остановка партии принята за повтор или отказ", e)
	}
}
