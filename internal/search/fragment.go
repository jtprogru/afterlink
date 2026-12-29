package search

import (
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
