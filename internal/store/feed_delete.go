package store

import "errors"

// ErrCommitUnknown означает, что повторять запись без проверки результата нельзя.
var ErrCommitUnknown = errors.New("результат фиксации не подтверждён")

// FeedDeletion — сводка для одной архивной подписки. Fingerprint остаётся на сервере.
type FeedDeletion struct {
	ID                                                                           int64
	Name, Host                                                                   string
	Observations, Total, Removed, Shared, KeptArticle, KeptSkipped, KeptReaction int64
	Fingerprint                                                                  string `json:"-"`
}
