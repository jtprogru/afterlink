package search

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

type Evidence struct {
	ID                                  source.ArticleID
	SnapshotID                          int64
	Title, Section, Before, Text, After string
}

// Fragment checks both databases against the verified source before returning any bytes.
func Fragment(ctx context.Context, s *store.Store, id source.ArticleID, snapshot int64, number int, version string) (Evidence, error) {
	var e Evidence
	if number < 1 || snapshot < 1 {
		return e, store.ErrNotFound
	}
	ids := []source.ArticleID{id}
	var d store.SearchDocument
	var expected block
	err := readIndex(ctx, s, func(tx *sql.Tx) error {
		sn, err := store.GetSnapshot(ctx, s.DB, id, snapshot)
		if err != nil {
			return err
		}
		if sn.MD.ID == 0 {
			return store.ErrNotFound
		}
		current, err := store.SearchRecords(ctx, s.DB, ids, 0)
		if err != nil {
			return err
		}
		d = current[id].SearchDocument
		if d.SnapshotID != snapshot || version != MapVersion {
			return ErrChanged
		}
		docs, err := indexed(ctx, tx, ids)
		if err != nil {
			return err
		}
		if docs[id] != d {
			return ErrChanged
		}
		err = tx.QueryRowContext(ctx, `SELECT kind,section,start,end FROM blocks WHERE article_id=? AND block_no=?`, id, number).Scan(&expected.kind, &expected.section, &expected.start, &expected.end)
		if errors.Is(err, sql.ErrNoRows) {
			return store.ErrNotFound
		}
		return err
	})
	if err != nil {
		return e, safeError(err)
	}
	md, err := markdown(ctx, s, d)
	if err != nil {
		return e, ErrFile
	}
	blocks, err := extract(ctx, md)
	if err != nil || len(blocks) < number {
		return e, ErrFile
	}
	b := blocks[number-1]
	if b.kind != expected.kind || b.section != expected.section || b.start != expected.start || b.end != expected.end {
		return e, ErrFile
	}
	after, err := store.SearchRecords(ctx, s.DB, ids, 0)
	if err != nil {
		return e, safeError(err)
	}
	if after[id].SearchDocument != d {
		return e, ErrChanged
	}
	return fragmentEvidence(d, blocks, number), nil
}

func fragmentEvidence(d store.SearchDocument, blocks []block, number int) Evidence {
	b := blocks[number-1]
	e := Evidence{ID: d.ID, SnapshotID: d.SnapshotID, Title: d.Title, Section: b.section, Text: b.raw}
	if number > 1 {
		prev := blocks[number-2].raw
		start := max(0, len(prev)-1024)
		for start < len(prev) && !utf8.RuneStart(prev[start]) {
			start++
		}
		e.Before = strings.TrimSpace(prev[start:])
	}
	if number < len(blocks) {
		e.After = clip(blocks[number].raw, 1024)
	}
	return e
}
