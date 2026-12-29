package store

type SourceInput struct {
	Name, HomeURL, Host, PathPrefix, Question, FeedURL string
	IntervalMinutes                                    int
}

type SourceRule struct {
	SourceInput
	ID, Revision  int64
	Subscriptions []Subscription
}

type Subscription struct {
	RateLimitedUntil                                                                  int64
	ID, FeedID, Revision, LastAttempt, LastSuccess, Next, Retry, ErrorCount, Baseline int64
	State, URL, Format, Error, Blocked, Summary, Shared                               string
	IntervalMinutes                                                                   int
}
