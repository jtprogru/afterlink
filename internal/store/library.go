package store

import "github.com/jtprogru/afterlink/internal/source"

type LibrarySubscription struct {
	ID   int64
	Name string
}

type LibraryRow struct {
	source.Metadata
	ID                              source.ArticleID
	Seq, HTMLID, MDID               int64
	Adapter, Origin, Status, Active string
	URL                             string
	Manual, Unavailable, HasError   bool
	MissingCopy                     bool
	Subscriptions                   []LibrarySubscription
}

type Library struct {
	Articles      []LibraryRow
	Subscriptions []LibrarySubscription
}
