package store

import "github.com/jtprogru/afterlink/internal/source"

type ArticleCard struct {
	ID                                     source.ArticleID
	Address                                source.Address
	Meta                                   source.Metadata
	Origin, Status, Error, CheckError      string
	Seq, CreatedAt, UpdatedAt              int64
	CheckedAt, UnavailableSince, Heartbeat *int64
	ManualPair, Busy, Paused, MissingCopy  bool
	Latest                                 CardJob
	RetryID                                int64
	RetryStage, RetryError                 string
	Current                                Snapshot
	History                                []Snapshot
	Subscriptions                          []LibrarySubscription
}

type CardJob struct {
	ID, BatchID, HTMLID, UpdatedAt, NextAt  int64
	Attempts                                int
	Operation, Stage, State, Error, Warning string
	SourceFailure, ResumeUpload             bool
}

func validCardAddress(id source.ArticleID, addr source.Address) bool {
	resolved, err := source.Resolve(addr.URL)
	return err == nil && resolved == addr && addr.ArticleID() == id
}
