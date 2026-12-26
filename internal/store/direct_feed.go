package store

// DirectFeed — прямая подписка без адреса, отпечатка и данных для опроса.
// Время в миллисекундах Unix; 0 означает неизвестный срок. Имя может быть пустым.
type DirectFeed struct {
	URLMask                                           bool
	ID, Revision                                      int64
	LastAttemptAt, LastSuccessAt, NextPollAt, RetryAt int64
	EnabledAt, BaselineAt, LimitedUntil, LeaseUntil   int64
	IntervalMinutes, Attempts, ErrorCount             int
	Name, Host, State, Format                         string
	Error, BlockedReason, Summary                     string
}
