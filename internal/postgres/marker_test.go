package postgres

import (
	"context"
	"errors"
	"io"
	"testing"
)

type cancelledMarker struct {
	Objects
	cancel context.CancelFunc
	stream bool
}

func (b cancelledMarker) Open(ctx context.Context, _ string) (io.ReadCloser, error) {
	b.cancel()
	if !b.stream {
		return nil, ctx.Err()
	}
	r, w := io.Pipe()
	_ = w.CloseWithError(ctx.Err())
	return r, nil
}

func TestMarkerCancellation(t *testing.T) {
	for _, stream := range []bool{false, true} {
		ctx, cancel := context.WithCancel(t.Context())
		l := Library{objects: cancelledMarker{cancel: cancel, stream: stream}}
		err := l.checkMarker(ctx)
		cancel()
		if !errors.Is(err, context.Canceled) {
			t.Errorf("stream=%t: отмена стала ошибкой хранилища: %v", stream, err)
		}
	}
}
