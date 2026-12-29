package store

import "github.com/jtprogru/afterlink/internal/source"

type Snapshot struct {
	ID, JobID, CreatedAt int64
	ArticleID            source.ArticleID
	Meta                 source.Metadata
	HTML, MD             Artifact
}
