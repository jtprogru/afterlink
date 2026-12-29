package store

type FeedScope struct {
	ID, EnabledAt    int64
	Host, PathPrefix string
	Priming          bool
}

type FeedLease struct {
	FinalAttempt                  bool
	Direct, Priming               bool // Участие и ожидание границы прямой подписки, независимо от Scopes.
	Host, URLDigest               string
	EnabledAt                     int64
	ID, Revision, Interval, Until int64
	Attempts                      int
	Token, URL, ETag, Modified    string
	Scopes                        []FeedScope
}

// NeedsFullIssue запрещает условный запрос, пока хотя бы одна подписка ждёт границы.
func (f FeedLease) NeedsFullIssue() bool {
	if f.Priming {
		return true
	}
	for _, scope := range f.Scopes {
		if scope.Priming {
			return true
		}
	}
	return false
}
