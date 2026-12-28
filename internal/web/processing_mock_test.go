package web

import (
	"context"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

const processingDigest = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

type processingRetries map[source.ArticleID]int64

type processingWrite struct {
	start   int64
	retry   processingRetries
	batch   int64
	action  string
	enable  store.Schedule
	disable int64
}

type processingMock struct {
	emptyApp
	t          *testing.T
	now, limit int64
	page       store.Processing
	card       store.ArticleCard
	want       *processingWrite
	result     int64
	err        error
}

func processingServer(t *testing.T) (*Server, *processingMock) {
	t.Helper()
	db := &processingMock{t: t, now: 100000}
	t.Cleanup(func() {
		if db.want != nil {
			t.Errorf("пропущена запись: %+v", *db.want)
		}
	})
	s := mockServer(t, db)
	s.now = func() time.Time { return time.UnixMilli(db.now) }
	return s, db
}

func (db *processingMock) Card(_ context.Context, id source.ArticleID) (store.ArticleCard, error) {
	if id != db.card.ID {
		db.t.Fatalf("Card(%s), ожидалась статья %s", id, db.card.ID)
	}
	return db.card, nil
}

func (db *processingMock) Processing(_ context.Context, limit, now int64) (store.Processing, error) {
	if limit != db.limit || now != db.now {
		db.t.Fatalf("Processing(%d, %d), ожидалось (%d, %d)", limit, now, db.limit, db.now)
	}
	return db.page, nil
}

func (db *processingMock) expect(want processingWrite, result int64, err error) {
	db.t.Helper()
	if db.want != nil {
		db.t.Fatalf("пропущена запись: %+v", *db.want)
	}
	db.want, db.result, db.err = &want, result, err
}

func (db *processingMock) write(got processingWrite, now int64) (int64, error) {
	db.t.Helper()
	if now != db.now || !reflect.DeepEqual(&got, db.want) {
		db.t.Fatalf("запись %+v в %d, ожидалась %+v в %d", got, now, db.want, db.now)
	}
	db.want = nil
	return db.result, db.err
}

func (db *processingMock) StartBatch(_ context.Context, count int64, digest string, now int64) (int64, error) {
	if digest != processingDigest {
		db.t.Fatalf("StartBatch: передан другой отпечаток %q", digest)
	}
	return db.write(processingWrite{start: count}, now)
}

func (db *processingMock) RetryBatch(_ context.Context, selected map[source.ArticleID]int64, now int64) (int64, error) {
	return db.write(processingWrite{retry: selected}, now)
}

func (db *processingMock) ControlBatch(_ context.Context, id int64, action string, now int64) error {
	_, err := db.write(processingWrite{batch: id, action: action}, now)
	return err
}

func (db *processingMock) EnableSchedule(_ context.Context, plan store.Schedule, now int64) error {
	_, err := db.write(processingWrite{enable: plan}, now)
	return err
}

func (db *processingMock) DisableSchedule(_ context.Context, id int64) error {
	_, err := db.write(processingWrite{disable: id}, db.now)
	return err
}

func processingArticle(seq int64) store.BatchArticle {
	return store.BatchArticle{ArticleID: source.ArticleID(fmt.Sprintf("%064x", seq)), Seq: seq}
}

func singleJobHistory(n int64) store.Processing {
	p := store.Processing{Counts: map[string]int{"succeeded": int(n)}}
	a := processingArticle(1)
	for i := n; i > 0; i-- {
		job := store.BatchJob{BatchArticle: a, ID: i, Operation: "process", State: "succeeded", UpdatedAt: 1000}
		p.History = append(p.History, store.Batch{ID: i, Kind: "single", State: "done", CreatedAt: 100, Succeeded: 1, Jobs: []store.BatchJob{job}})
	}
	return p
}
