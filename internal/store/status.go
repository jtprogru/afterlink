package store

import (
	"context"
	"fmt"
)

// Health checks the primary catalog without opening the derived search index.
func (s *Store) Health(ctx context.Context) error {
	var ready int
	return s.DB.QueryRowContext(ctx, `SELECT 1 FROM library_meta WHERE instance_id=?`, s.InstanceID).Scan(&ready)
}

// Status takes one consistent, read-only snapshot, including leases left by interrupted workers.
func (s *Store) Status(ctx context.Context) (string, error) {
	var articles, snapshots, batches, schedules, sources, subscriptions, feeds, discoveries, checks, jobs, attempts, queued, running, waiting, succeeded, failed, cancelled int64
	var lease, heartbeat int64
	err := s.DB.QueryRowContext(ctx, `SELECT
 (SELECT count(*) FROM articles), (SELECT count(*) FROM snapshots), (SELECT count(*) FROM batches),
 (SELECT count(*) FROM schedules WHERE enabled=1), (SELECT count(*) FROM sources), (SELECT count(*) FROM subscriptions),
 (SELECT count(*) FROM feeds), (SELECT count(*) FROM discoveries), (SELECT count(*) FROM articles WHERE checked_at IS NOT NULL),
 count(*), coalesce(sum(attempts),0), count(*) FILTER(WHERE state='queued'),count(*) FILTER(WHERE state='running'),
 count(*) FILTER(WHERE state='retry_wait'),count(*) FILTER(WHERE state='succeeded'),count(*) FILTER(WHERE state='failed'),
 count(*) FILTER(WHERE state='cancelled'),coalesce(min(lease_until),0),coalesce((SELECT heartbeat_at FROM worker_status WHERE id=1),0) FROM jobs`).Scan(
		&articles, &snapshots, &batches, &schedules, &sources, &subscriptions, &feeds, &discoveries, &checks, &jobs, &attempts, &queued, &running, &waiting, &succeeded, &failed, &cancelled, &lease, &heartbeat)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("articles=%d snapshots=%d batches=%d schedules=%d sources=%d subscriptions=%d feeds=%d discoveries=%d checks=%d jobs=%d attempts=%d queued=%d running=%d retry_wait=%d succeeded=%d failed=%d cancelled=%d lease_until_ms=%d heartbeat_ms=%d", articles, snapshots, batches, schedules, sources, subscriptions, feeds, discoveries, checks, jobs, attempts, queued, running, waiting, succeeded, failed, cancelled, lease, heartbeat), nil
}
