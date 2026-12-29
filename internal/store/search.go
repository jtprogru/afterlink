package store

import "github.com/jtprogru/afterlink/internal/source"

type SearchDocument struct {
	ID                                    source.ArticleID
	Seq, SnapshotID                       int64
	MD                                    Artifact
	Title, Author, Site, URL, PublishedAt string
}
