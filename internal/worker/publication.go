package worker

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"time"

	"github.com/jtprogru/afterlink/internal/article"
	"github.com/jtprogru/afterlink/internal/httpclient"
	"github.com/jtprogru/afterlink/internal/logging"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

// DownloadStore owns durable job state; neither SQL nor bucket keys cross this boundary.
type DownloadStore interface {
	DownloadSource(context.Context, store.Publication) (source.Address, []byte, error)
	ImageSource(context.Context, store.Publication) (source.Address, []byte, error)
	PageGate(store.Publication, int) httpclient.Gate
	HTTPGate(store.Publication) httpclient.Gate
	DeferDownload(context.Context, store.Publication, int64, string, int, *store.PageCheck) (cancelled bool, err error)
	CheckpointHTML(context.Context, store.Publication, []byte, source.Metadata) (store.Publication, error)
	CachedImage(context.Context, store.Publication, string) (int64, error)
	SaveImage(context.Context, store.Publication, string, []byte, string) error
	FinishImages(context.Context, store.Publication, bool) error
	StageMarkdown(context.Context, store.Publication, []byte, bool) error
	Publish(context.Context, store.Publication) (int64, error)
	FailDownload(context.Context, store.Publication, string, *store.PageCheck) error
}

type WorkQueue interface {
	DownloadStore
	ClaimWork(context.Context, int64) (store.Work, bool, error)
}

func publicationClock(c *httpclient.Client) func() time.Time {
	if c.Now != nil {
		return c.Now
	}
	return time.Now
}

// WorkOnce возвращает признак захвата задания, а не успеха загрузки.
func WorkOnce(ctx context.Context, s WorkQueue, c *httpclient.Client) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	now := publicationClock(c)
	at := now()
	w, ok, err := s.ClaimWork(ctx, at.UnixMilli())
	if err != nil {
		return ok, err
	}
	logging.Stats(ctx).QueueCheck(ok, at)
	if !ok {
		return false, nil
	}
	if w.BatchID > 0 {
		ctx = logging.WithLogger(ctx, logging.From(ctx).With("batch_id", w.BatchID))
	}
	started := time.Now()
	logging.From(ctx).Info("Задание взято", "component", "queue", "event", "job.claimed",
		"job_id", w.JobID, "attempts_used", w.Attempts, "max_attempts", c.Policy.MaxAttempts)
	result, err := processPublication(ctx, s, &w, c)
	result.finish(ctx, w, c.Policy.MaxAttempts, time.Since(started), err)
	return true, err
}

// Download processes an explicitly leased operation, not a catalog addition.
// Storage errors leave the reservation available for recovery with the same keys.
func Download(ctx context.Context, s DownloadStore, j store.Publication, c *httpclient.Client) (int64, error) {
	result, err := processPublication(ctx, s, &store.Work{Publication: j}, c)
	if result.problem != nil {
		return 0, errors.Join(result.problem, err)
	}
	return result.snapshot, err
}

type jobOutcome string

const (
	jobPublished    jobOutcome = "published"
	jobImagesDone   jobOutcome = "images_done"
	jobWaitingGate  jobOutcome = "waiting_gate"
	jobRetryWait    jobOutcome = "retry_wait"
	jobFailed       jobOutcome = "failed"
	jobCancelled    jobOutcome = "cancelled"
	jobLeaseLost    jobOutcome = "lease_lost"
	jobInterrupted  jobOutcome = "interrupted"
	jobStorageError jobOutcome = "storage_error"
)

type publicationResult struct {
	outcome          jobOutcome
	stage, reason    string
	snapshot, nextAt int64
	httpStatus       int
	incomplete       bool
	problem          error
}

func publicationError(ctx context.Context, err error) (jobOutcome, string) {
	switch {
	case errors.Is(err, store.ErrLease):
		return jobLeaseLost, "lease_lost"
	case ctx.Err() != nil && errors.Is(err, ctx.Err()):
		return jobInterrupted, "cancelled"
	case errors.Is(err, store.ErrBucket):
		return jobStorageError, "bucket"
	case errors.Is(err, store.ErrDatabase):
		return jobStorageError, "database"
	case errors.Is(err, store.ErrConflict):
		return jobStorageError, "changed"
	case errors.Is(err, store.ErrBinding):
		return jobStorageError, "binding"
	case errors.Is(err, store.ErrInvalid):
		return jobStorageError, "invalid"
	default:
		return jobStorageError, "unknown"
	}
}

func (r publicationResult) finish(ctx context.Context, w store.Work, maxAttempts int, d time.Duration, err error) {
	// SaveRetry может вернуть отмену уже после фиксации результата.
	if r.outcome == "" {
		r.outcome, r.reason = publicationError(ctx, err)
	}
	logging.Stats(ctx).Finished(string(r.outcome))
	level, msg := slog.LevelInfo, "Задание завершено"
	switch r.outcome {
	case jobPublished:
		msg = "Копия сохранена"
	case jobImagesDone:
		msg = "Дозагрузка изображений завершена"
	case jobWaitingGate:
		msg = "Задание ожидает допуска HTTP"
	case jobRetryWait:
		level, msg = slog.LevelWarn, "Назначен повтор загрузки"
	case jobFailed:
		level, msg = slog.LevelWarn, "Задание завершилось ошибкой"
		if r.reason == "corrupt" {
			level = slog.LevelError
		}
	case jobCancelled:
		msg = "Задание отменено при остановке партии"
	case jobLeaseLost:
		level, msg = slog.LevelWarn, "Захват задания утрачен"
	case jobInterrupted:
		msg = "Обработка прервана"
	case jobStorageError:
		level, msg = slog.LevelError, "Ошибка хранилища при обработке задания"
	}
	attrs := []slog.Attr{
		slog.String("component", "queue"), slog.String("event", "job.finished"), slog.Int64("job_id", w.JobID),
		slog.String("outcome", string(r.outcome)), slog.String("stage", r.stage), slog.Int64("duration_ms", d.Milliseconds()),
		slog.Int("attempts_used", w.Attempts), slog.Int("max_attempts", maxAttempts),
	}
	if r.reason != "" {
		attrs = append(attrs, slog.String("reason", r.reason))
	}
	if r.httpStatus > 0 {
		attrs = append(attrs, slog.Int("http_status", r.httpStatus))
	}
	if r.nextAt > 0 {
		attrs = append(attrs, slog.Time("next_at", time.UnixMilli(r.nextAt).UTC()))
	}
	if r.outcome == jobPublished && r.snapshot > 0 {
		attrs = append(attrs, slog.Int64("snapshot_id", r.snapshot))
	}
	if r.incomplete && (r.outcome == jobPublished || r.outcome == jobImagesDone) {
		level = slog.LevelWarn
		attrs = append(attrs, slog.Bool("images_incomplete", true))
	}
	logging.From(ctx).LogAttrs(ctx, level, msg, attrs...)
}

func processPublication(parent context.Context, s DownloadStore, w *store.Work, c *httpclient.Client) (publicationResult, error) {
	var result publicationResult
	j := w.Publication
	ctx := parent
	if j.JobID > 0 {
		ctx = logging.WithLogger(parent, logging.From(parent).With("job_id", j.JobID))
	}
	started := time.Now()
	stage := func(name string, attrs ...slog.Attr) {
		result.stage = name
		l := logging.From(ctx)
		if l.Enabled(ctx, slog.LevelDebug) {
			attrs = append(attrs, slog.String("component", "queue"), slog.String("event", "job.stage"),
				slog.String("stage", name), slog.Int64("duration_ms", time.Since(started).Milliseconds()))
			l.LogAttrs(ctx, slog.LevelDebug, "Этап обработки задания", attrs...)
		}
		started = time.Now()
	}
	load := s.DownloadSource
	if w.ImagesOnly {
		load = s.ImageSource
	}
	var check *store.PageCheck
	fail := func(reason string, cause error) (publicationResult, error) {
		if ctx.Err() != nil {
			return result, ctx.Err()
		}
		result.problem = cause
		err := s.FailDownload(ctx, j, reason, check)
		if err == nil {
			result.outcome, result.reason = jobFailed, reason
			switch {
			case errors.Is(cause, httpclient.ErrUnsafe):
				result.reason = "unsafe"
			case errors.Is(cause, httpclient.ErrTransport):
				result.reason = "transport"
			}
		} else {
			result.stage = "fail"
		}
		return result, err
	}
	addr, raw, err := load(ctx, j)
	if err != nil {
		stage("load")
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, store.ErrInvalid) || errors.Is(err, store.ErrNotFound) {
			return fail("corrupt", err)
		}
		return result, err
	}
	if w.LocalOnly && raw == nil {
		stage("load")
		return fail("corrupt", store.ErrNotFound)
	}
	fromSite := raw == nil && !w.ImagesOnly
	if fromSite {
		stage("load", slog.String("source", "site"))
		r, err := fetchPage(ctx, s, w, c, addr)
		stage("fetch", slog.Int("redirects", w.RedirectHops), slog.Int("bytes", len(r.Body)))
		result.httpStatus = r.Status
		retry := r.Temporary && w.Attempts < c.Policy.MaxAttempts
		if err != nil && !siteError(err) && !retry {
			return result, err
		}
		if r.Sent && (err != nil || r.Status != 200) {
			check = &store.PageCheck{Message: httpclient.ErrTransport.Error()}
			if err == nil || retry && r.Status != 0 {
				check.Message = fmt.Sprintf("HTTP %d", r.Status)
				check.Unavailable = unavailableStatus(r.Status)
			} else if !r.Temporary {
				check.Message = httpclient.ErrResponse.Error()
			}
		}
		if retry || r.Until != 0 {
			until, url, hops := r.Until, w.RedirectURL, w.RedirectHops
			outcome := jobWaitingGate
			if retry {
				// Новая попытка начинается с оригинала, а не с последнего перехода.
				until, url, hops = r.RetryAt, "", 0
				outcome = jobRetryWait
				result.problem = fmt.Errorf("повтор в %s", deadline(until))
			} else {
				result.problem = fmt.Errorf("пауза HTTP для %s до %s", addr.Adapter, deadline(until))
			}
			result.stage = "defer"
			save := func(write context.Context) error {
				cancelled, err := s.DeferDownload(write, j, until, url, hops, check)
				if err != nil {
					return err
				}
				if cancelled {
					result.outcome = jobCancelled
				} else {
					result.outcome, result.nextAt = outcome, until
					if retry && r.Status == 0 {
						result.reason = "transport"
					}
				}
				return nil
			}
			if retry {
				err = httpclient.SaveRetry(ctx, save)
			} else {
				err = save(ctx)
			}
			return result, err
		}
		if err != nil || r.Status != 200 {
			if err == nil {
				err = fmt.Errorf("HTTP %d", r.Status)
			}
			if r.Temporary || unavailableStatus(r.Status) {
				return fail("unavailable", err)
			}
			return fail("http", err)
		}
		raw = r.Body
	} else {
		stage("load", slog.String("source", "local"), slog.Int("bytes", len(raw)))
	}
	doc, err := source.ExtractPage(ctx, addr, w.RedirectURL, raw)
	stage("extract")
	if err != nil {
		if fromSite {
			check = &store.PageCheck{Message: err.Error(), Unavailable: errors.Is(err, source.ErrPaywall)}
			if check.Unavailable {
				return fail("unavailable", err)
			}
		}
		return fail("extract", err)
	}
	var md []byte
	if !w.ImagesOnly {
		j, err = s.CheckpointHTML(ctx, j, raw, doc.Meta)
		if j.JobID > 0 && j.JobID != w.JobID {
			ctx = logging.WithLogger(parent, logging.From(parent).With("job_id", j.JobID))
			if w.JobID > 0 {
				logging.From(ctx).Info("Задание заменено после утраты HTML", "component", "queue", "event", "job.replaced", "previous_job_id", w.JobID)
			}
			w.Publication = j
		}
		stage("checkpoint")
		if err != nil {
			if errors.Is(err, store.ErrConflict) {
				return fail("changed", err)
			}
			return result, err
		}
		conversion, cancel := context.WithTimeout(ctx, 30*time.Second)
		md, err = article.MarkdownDocument(conversion, doc.Body, doc.Meta.Title, addr.URL, doc.Meta.Complexity, doc.Meta.Labels)
		expired := conversion.Err() != nil
		cancel()
		stage("convert", slog.Int("bytes", len(md)))
		if err != nil || expired || len(md) == 0 {
			return fail("convert", errors.New("не удалось преобразовать статью в Markdown"))
		}
	}
	if !w.LocalOnly {
		images, err := downloadImages(ctx, s, j, c, addr, doc)
		stage("images", slog.Int("cached", images.cached), slog.Int("downloaded", images.downloaded),
			slog.Int("failed", images.failed), slog.Int("skipped", images.skipped), slog.Int("left", images.left))
		if err != nil {
			return result, err
		}
		result.incomplete = images.failed+images.skipped+images.left > 0
	}
	if w.ImagesOnly {
		err = s.FinishImages(ctx, j, result.incomplete)
		if err == nil {
			result.outcome = jobImagesDone
		} else {
			result.stage = "finish_images"
		}
		return result, err
	}
	err = s.StageMarkdown(ctx, j, md, result.incomplete)
	stage("stage_markdown", slog.Int("bytes", len(md)))
	if err != nil {
		return result, err
	}
	result.snapshot, err = s.Publish(ctx, j)
	stage("publish")
	if err == nil {
		result.outcome = jobPublished
	}
	return result, err
}

func fetchPage(ctx context.Context, s DownloadStore, w *store.Work, c *httpclient.Client, addr source.Address) (httpclient.Response, error) {
	next := addr
	if w.RedirectHops != 0 || w.RedirectURL != "" {
		var err error
		next, err = redirect(addr, w.RedirectURL)
		if err != nil || next.URL != w.RedirectURL || w.RedirectHops < 1 || w.RedirectHops > 3 || w.Attempts < 1 {
			return httpclient.Response{}, httpclient.ErrUnsafe
		}
	}
	if w.Attempts > c.Policy.MaxAttempts || w.Attempts == c.Policy.MaxAttempts && w.RedirectHops == 0 {
		return httpclient.Response{}, httpclient.ErrResponse
	}
	for {
		first := w.RedirectHops == 0
		req := httpclient.Request{Kind: "html", URL: next.URL, Address: addr, Attempt: w.Attempts}
		if first {
			req.Attempt++
			req.Gate = s.PageGate(w.Publication, req.Attempt)
		} else {
			req.Gate = s.HTTPGate(w.Publication)
		}
		r, err := getWithSpacing(ctx, c, req, first, publicationClock(c))
		if first && r.Sent {
			w.Attempts = req.Attempt
		}
		if err != nil {
			return r, err
		}
		switch r.Status {
		case 301, 302, 303, 307, 308:
			next, err = redirect(next, r.Headers.Get("Location"))
			if err != nil || w.RedirectHops >= 3 {
				return r, httpclient.ErrUnsafe
			}
			w.RedirectHops++
			w.RedirectURL = next.URL
		default:
			return r, nil
		}
	}
}

type imageCounts struct{ cached, downloaded, failed, skipped, left int }

func downloadImages(ctx context.Context, s DownloadStore, j store.Publication, c *httpclient.Client, addr source.Address, doc *source.Document) (imageCounts, error) {
	urls, _, _, skipped := imageSources(doc, addr)
	counts := imageCounts{skipped: skipped, left: len(urls)}
	budget := int64(64 << 20)
	var pending []string
	for _, url := range urls {
		n, err := s.CachedImage(ctx, j, article.ImageHash(url))
		if err != nil {
			return counts, err
		}
		budget -= n
		if n == 0 {
			pending = append(pending, url)
		} else {
			counts.cached++
			counts.left--
		}
	}
	for _, url := range pending {
		if budget <= 0 {
			break
		}
		req := httpclient.Request{Kind: "img", URL: url, Address: addr, Attempt: 1, Gate: s.HTTPGate(j)}
		r, err := getWithSpacing(ctx, c, req, false, publicationClock(c))
		if err != nil && !siteError(err) {
			return counts, err
		}
		if r.Until > 0 {
			break
		}
		counts.left--
		if r.Status == 429 {
			counts.failed++
			break
		}
		if err != nil || r.Status != 200 || int64(len(r.Body)) > budget {
			counts.failed++
			continue
		}
		if err := s.SaveImage(ctx, j, article.ImageHash(url), r.Body, r.MIME); err != nil {
			counts.failed++
			if errors.Is(err, store.ErrImageChanged) {
				continue
			}
			return counts, err
		}
		counts.downloaded++
		budget -= int64(len(r.Body))
	}
	return counts, nil
}
