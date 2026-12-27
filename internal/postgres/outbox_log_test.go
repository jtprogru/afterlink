package postgres

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jtprogru/afterlink/internal/logging"
	"github.com/jtprogru/afterlink/internal/store"
)

func indexLog(ctx context.Context, out *bytes.Buffer) context.Context {
	return logging.WithLogger(ctx, slog.New(slog.NewJSONHandler(out, nil)))
}

func TestIndexRetryLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var l, other Library
		var out bytes.Buffer
		ctx := indexLog(t.Context(), &out)
		e := indexEvent{id: 1, snapshot: 7, attempts: 2, article: "private", token: "private"}
		next := time.Now().Add(time.Hour)
		err := errors.Join(store.ErrBucket, errors.New("private"))
		for range 10 {
			l.logIndexRetry(ctx, e, err, next)
			e.id++
		}
		l.logIndexRetry(ctx, e, store.ErrDatabase, next)
		other.logIndexRetry(ctx, e, err, next)
		if strings.Count(out.String(), "index.retry") != 3 || strings.Contains(out.String(), "private") {
			t.Fatal("повторы должны группироваться по причине внутри одной сессии, без частных данных")
		}
		out.Reset()
		time.Sleep(time.Minute)
		l.logIndexRetry(ctx, e, err, next)
		var m map[string]any
		if json.Unmarshal(out.Bytes(), &m) != nil || m["suppressed"] != 9.0 || m["reason"] != "bucket" || m["outbox_id"] != 11.0 || m["next_at"] != next.UTC().Format(time.RFC3339Nano) {
			t.Fatal("нет сводки повторов за минуту")
		}
	})
}
