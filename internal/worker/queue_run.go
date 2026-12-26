package worker

import (
	"context"
	"errors"
	"time"

	"github.com/jtprogru/afterlink/internal/httpclient"
	"github.com/jtprogru/afterlink/internal/store"
)

// RunQueue последовательно выполняет доступные задания до отмены контекста.
func RunQueue(ctx context.Context, s WorkQueue, c *httpclient.Client) error {
	for ctx.Err() == nil {
		taken, err := WorkOnce(ctx, s, c)
		if err != nil && !errors.Is(err, store.ErrLease) {
			if errors.Is(err, ctx.Err()) {
				return nil
			}
			return err
		}
		if !taken && wait(ctx, time.Second) != nil {
			break
		}
	}
	return nil
}
