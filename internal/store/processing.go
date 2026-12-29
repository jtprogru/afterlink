package store

type Processing struct {
	Preview              BatchPreview
	EstimateSeconds      int64
	History              []Batch
	Counts               map[string]int
	Running              []BatchArticle
	Heartbeat, NextRetry *int64
	Recent               bool
	Limits               []ProcessingLimit
	RateLimited          []string
	Schedule             *Schedule
	Runs                 []TimerRun
}

type Batch struct {
	ID, CreatedAt                int64
	Kind, State                  string
	Jobs                         []BatchJob
	Succeeded, Failed, Cancelled int
}

func (b Batch) Finished() int { return b.Succeeded + b.Failed + b.Cancelled }

type BatchJob struct {
	BatchArticle
	ID, UpdatedAt, NextAt, Attempts         int64
	State, Stage, Operation, Error, Warning string
}

type ProcessingLimit struct {
	Key, Reason      string
	Until, Remaining int64
}

type TimerRun struct {
	ScheduledAt, RunAt, FirstSeq, LastSeq int64
	Reason                                string
	Batch                                 *Batch
}
