package logging

import (
	"sync"
	"testing"
	"time"
)

func TestStatsIntervals(t *testing.T) {
	ctx := WithWorkerStats(t.Context())
	s := Stats(ctx)
	at := time.Now()
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for range 100 {
				s.QueueCheck(true, at)
				s.Finished("published")
				s.Finished("failed")
				s.Finished("interrupted")
				s.Finished("waiting_gate")
				s.Finished("retry_wait")
				s.Indexed()
				s.FeedChecked()
			}
		})
	}
	a := s.take()
	wg.Wait()
	b := s.take()
	last := s.take()
	if a.checks+b.checks != 400 || a.claimed+b.claimed != 400 || a.published+b.published != 400 || a.failed+b.failed != 400 || a.deferred+b.deferred != 800 || a.indexed+b.indexed != 400 || a.feeds+b.feeds != 400 || last != (counts{last: at}) {
		t.Fatal(a, b, last)
	}
}
