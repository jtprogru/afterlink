package web

import (
	"net/http"
	"slices"
	"strconv"

	"github.com/jtprogru/afterlink/internal/httpclient"
	"github.com/jtprogru/afterlink/internal/store"
)

type uiProcessingData struct {
	Status                                    string
	Filters                                   []jobFilter
	Counts                                    map[string]int
	Running, Retries                          []uiBatchArticle
	Limits                                    []uiProcessingLimit
	Worker, TimerCommand                      string
	Heartbeat, NextRetry                      *int64
	Preview                                   uiBatchPreview
	Schedule                                  *uiSchedule
	Plan                                      uiSchedule
	Checked, Conflict                         bool
	Zones                                     []string
	History                                   []uiBatch
	BatchID                                   string
	Jobs                                      []uiBatchJob
	Runs                                      []uiTimerRun
	Paging, JobPaging, RetryPaging, RunPaging uiPage
}

type uiProcessingLimit struct {
	Key, Reason      string
	Until, Remaining int64
}

type uiBatchPreview struct {
	Limit, Expected, Estimate  string
	Count, Requests, Missing   int64
	Busy, Check, Failed, Saved int
}

type uiSchedule struct {
	ID, Zone, Cap string
	Period        int64
	NextAt        *int64
}

type uiBatchArticle struct {
	ArticleID, Title string
	FailedJobID      string `json:",omitempty"`
}

type uiBatch struct {
	ID, Kind, State, Result, Tone                 string
	CreatedAt                                     *int64
	Total, Finished, Succeeded, Failed, Cancelled int
	CanControl                                    bool
	Single                                        *uiBatchArticle
	Operation                                     string
}

type uiBatchJob struct {
	uiBatchArticle
	ID, State, Status, Operation, Stage, Error, Warning string
	Attempts                                            int64
	UpdatedAt, NextAt                                   *int64
}

type uiTimerRun struct {
	ScheduledAt, RunAt        *int64
	Reason, FirstSeq, LastSeq string
	Batch                     *uiBatch
}

func batchArticle(a store.BatchArticle) uiBatchArticle {
	out := uiBatchArticle{ArticleID: string(a.ArticleID), Title: a.Title}
	if out.Title == "" {
		out.Title = "Статья №" + uiID(a.Seq)
	}
	if a.FailedJobID != 0 {
		out.FailedJobID = uiID(a.FailedJobID)
	}
	return out
}

func scheduleDTO(p store.Schedule) uiSchedule {
	return uiSchedule{ID: uiID(p.ID), Zone: p.Zone, Cap: uiID(p.Cap), Period: p.Period, NextAt: uiTime(p.NextAt)}
}

func (s *Server) batchSummary(b store.Batch) uiBatch {
	out := uiBatch{
		ID: uiID(b.ID), Kind: processingLabels[b.Kind], State: b.State, CreatedAt: uiTime(b.CreatedAt),
		Result: processingView{}.Result(b), Tone: processingView{}.Tone(b),
		Total: len(b.Jobs), Finished: b.Finished(), Succeeded: b.Succeeded, Failed: b.Failed, Cancelled: b.Cancelled,
		CanControl: b.State == "paused" || b.State == "active" && (s.direct == nil || b.Kind != "single"),
	}
	if b.Kind == "single" && len(b.Jobs) > 0 {
		a := batchArticle(b.Jobs[0].BatchArticle)
		out.Single = &a
		out.Operation = processingLabels[b.Jobs[0].Operation]
	}
	return out
}

// Якорь выбирает страницу в том же снимке, что и история: новые запуски сдвигают номера страниц.
func processingBounds(r *http.Request, key string, total, anchor int) (int, int, uiPage, error) {
	start, end, page, err := uiBounds(r, key, total)
	if err == nil && anchor >= 0 {
		page.Page = anchor/page.Size + 1
		start = (page.Page - 1) * page.Size
		end = min(total, start+page.Size)
		page.HasNext = end < total
	}
	return start, end, page, err
}

func processingAnchor(r *http.Request, history []store.Batch) (int, int, error) {
	q := r.URL.Query()
	if !q.Has("batch") && !q.Has("job") {
		return -1, -1, nil
	}
	if q.Has("batch") {
		id, err := strconv.ParseInt(q.Get("batch"), 10, 64)
		// У одиночных запусков без управляемой партии номера отрицательные.
		if err != nil || id == 0 || uiID(id) != q.Get("batch") || q.Has("job") {
			return -1, -1, store.ErrInvalid
		}
		for i, b := range history {
			if b.ID == id {
				return i, -1, nil
			}
		}
	} else {
		id, ok := articleNumber(q.Get("job"))
		if !ok {
			return -1, -1, store.ErrInvalid
		}
		for i, b := range history {
			for j, job := range b.Jobs {
				if job.ID == id {
					return i, j, nil
				}
			}
		}
	}
	return -1, -1, store.ErrNotFound
}

func (s *Server) uiProcessing(r *http.Request, name string, data any) (any, error) {
	p := data.(processingView)
	batch, job, err := processingAnchor(r, p.History)
	if err != nil {
		return nil, err
	}
	history := p.VisibleHistory()
	var jobs []store.BatchJob
	if batch >= 0 {
		b := p.History[batch]
		jobs = p.VisibleJobs(b)
		if p.Status != "" {
			batch = slices.IndexFunc(history, func(item store.Batch) bool { return item.ID == b.ID })
			if job >= 0 {
				id := b.Jobs[job].ID
				job = slices.IndexFunc(jobs, func(item store.BatchJob) bool { return item.ID == id })
				// При обновлении задание могло выйти из выбранного статуса.
				if job < 0 {
					batch, jobs = -1, nil
				}
			}
		}
	}
	start, end, page, err := processingBounds(r, "page", len(history), batch)
	if err != nil {
		return nil, err
	}
	v := p.Preview
	d := uiProcessingData{
		Status: p.Status, Filters: p.Filters(), Counts: p.Counts, NextRetry: p.NextRetry, Heartbeat: p.Heartbeat,
		Plan: scheduleDTO(p.Plan), Checked: p.Checked, Conflict: p.Conflict, Zones: append([]string{}, p.Zones...),
		Preview: uiBatchPreview{Limit: p.Limit, Expected: p.Expected, Estimate: p.Estimate, Count: v.Count, Requests: v.Requests, Missing: v.Missing, Busy: v.Busy, Check: v.Check, Failed: v.Failed, Saved: v.Saved},
		History: []uiBatch{}, Jobs: []uiBatchJob{}, Runs: []uiTimerRun{}, Retries: []uiBatchArticle{}, Running: []uiBatchArticle{}, Limits: []uiProcessingLimit{}, Paging: page,
	}
	for _, b := range history[start:end] {
		d.History = append(d.History, s.batchSummary(b))
	}
	if batch >= 0 {
		d.BatchID = uiID(history[batch].ID)
	}
	start, end, d.JobPaging, err = processingBounds(r, "jobs", len(jobs), job)
	if err != nil {
		return nil, err
	}
	for _, j := range jobs[start:end] {
		d.Jobs = append(d.Jobs, uiBatchJob{
			uiBatchArticle: batchArticle(j.BatchArticle), ID: uiID(j.ID), State: j.State, Status: p.Label(j.State), Operation: p.Label(j.Operation), Stage: p.Stages[j.Stage],
			Attempts: j.Attempts, UpdatedAt: uiTime(j.UpdatedAt), NextAt: uiTime(j.NextAt), Error: j.Error, Warning: j.Warning,
		})
	}
	start, end, d.RetryPaging, err = uiBounds(r, "retries", len(v.Retries))
	if err != nil {
		return nil, err
	}
	for _, a := range v.Retries[start:end] {
		d.Retries = append(d.Retries, batchArticle(a))
	}
	start, end, d.RunPaging, err = uiBounds(r, "runs", len(p.Runs))
	if err != nil {
		return nil, err
	}
	for _, run := range p.Runs[start:end] {
		item := uiTimerRun{ScheduledAt: uiTime(run.ScheduledAt), RunAt: uiTime(run.RunAt), Reason: p.Label(run.Reason)}
		if run.Batch != nil {
			b := s.batchSummary(*run.Batch)
			item.Batch, item.FirstSeq, item.LastSeq = &b, uiID(run.FirstSeq), uiID(run.LastSeq)
		}
		d.Runs = append(d.Runs, item)
	}
	if p.Schedule != nil {
		active := scheduleDTO(*p.Schedule)
		d.Schedule = &active
	}
	for _, a := range p.Running {
		d.Running = append(d.Running, batchArticle(a))
	}
	for _, l := range p.Limits {
		if u, err := httpclient.ValidateURL("https://" + l.Key); err == nil && u.Host == l.Key {
			d.Limits = append(d.Limits, uiProcessingLimit{Key: l.Key, Reason: l.Reason, Until: l.Until, Remaining: l.Remaining})
		}
	}
	d.TimerCommand = "afterlink schedule-once --data-dir DIR"
	if s.direct != nil {
		d.TimerCommand = "afterlink schedule-once"
	}
	if s.installed {
		d.TimerCommand = "make docker-schedule-once"
	}
	switch {
	case s.workerEnabled:
		d.Worker = "Этот сервер запущен с обработчиком."
	case s.installed:
		d.Worker = "Для очереди нужен отдельный обработчик. Запуск: make docker-worker-up. Для одного задания: make docker-work-once."
	case s.direct != nil:
		d.Worker = "Этот сервер запущен без обработчика. Для очереди запустите worker. Для одного задания — work-once."
	case p.Recent:
		d.Worker = "Обработчик активен."
	default:
		d.Worker = "Нет свежего сигнала обработчика. Запустите worker или сервер с флагом --worker. Для одного задания — work-once."
	}
	return d, nil
}
