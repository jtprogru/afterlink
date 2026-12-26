package worker

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"time"

	"github.com/jtprogru/afterlink/internal/article"
	"github.com/jtprogru/afterlink/internal/httpclient"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

// DownloadStore owns durable job state; neither SQL nor bucket keys cross this boundary.
type DownloadStore interface {
	DownloadSource(context.Context, store.Publication) (source.Address, []byte, error)
	ImageSource(context.Context, store.Publication) (source.Address, []byte, error)
	PageGate(store.Publication, int) httpclient.Gate
	HTTPGate(store.Publication) httpclient.Gate
	DeferDownload(context.Context, store.Publication, int64, string, int, *store.PageCheck) error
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
	w, ok, err := s.ClaimWork(ctx, now().UnixMilli())
	if err != nil || !ok {
		return ok, err
	}
	_, err = processPublication(ctx, s, w, c)
	return true, err
}

// Download processes an explicitly leased operation, not a catalog addition.
// Storage errors leave the reservation available for recovery with the same keys.
func Download(ctx context.Context, s DownloadStore, j store.Publication, c *httpclient.Client) (int64, error) {
	result, err := processPublication(ctx, s, store.Work{Publication: j}, c)
	if result.problem != nil {
		return 0, errors.Join(result.problem, err)
	}
	return result.snapshot, err
}

type publicationResult struct {
	snapshot int64
	problem  error
}

func processPublication(ctx context.Context, s DownloadStore, w store.Work, c *httpclient.Client) (publicationResult, error) {
	j := w.Publication
	load := s.DownloadSource
	if w.ImagesOnly {
		load = s.ImageSource
	}
	var check *store.PageCheck
	fail := func(reason string, cause error) (publicationResult, error) {
		if ctx.Err() != nil {
			return publicationResult{}, ctx.Err()
		}
		return publicationResult{problem: cause}, s.FailDownload(ctx, j, reason, check)
	}
	addr, raw, err := load(ctx, j)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, store.ErrInvalid) || errors.Is(err, store.ErrNotFound) {
			return fail("corrupt", err)
		}
		return publicationResult{}, err
	}
	if w.LocalOnly && raw == nil {
		return fail("corrupt", store.ErrNotFound)
	}
	fromSite := raw == nil && !w.ImagesOnly
	if fromSite {
		r, err := fetchPage(ctx, s, &w, c, addr)
		retry := r.Temporary && w.Attempts < c.Policy.MaxAttempts
		if err != nil && !siteError(err) && !retry {
			return publicationResult{}, err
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
		if retry {
			// Новая попытка начинается с оригинала, а не с последнего перехода.
			pause := fmt.Errorf("повтор в %s", deadline(r.RetryAt))
			return publicationResult{problem: pause}, httpclient.SaveRetry(ctx, func(write context.Context) error {
				return s.DeferDownload(write, j, r.RetryAt, "", 0, check)
			})
		}
		if r.Until != 0 {
			pause := fmt.Errorf("пауза HTTP для %s до %s", addr.Adapter, deadline(r.Until))
			return publicationResult{problem: pause}, s.DeferDownload(ctx, j, r.Until, w.RedirectURL, w.RedirectHops, check)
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
	}
	doc, err := source.Extract(ctx, addr, raw)
	if err != nil {
		if fromSite {
			check = &store.PageCheck{Message: "Не удалось извлечь статью из HTML"}
			if errors.Is(err, source.ErrPaywall) {
				check.Message, check.Unavailable = source.ErrPaywall.Error(), true
				return fail("unavailable", err)
			}
		}
		return fail("extract", err)
	}
	var md []byte
	if !w.ImagesOnly {
		j, err = s.CheckpointHTML(ctx, j, raw, doc.Meta)
		if err != nil {
			if errors.Is(err, store.ErrConflict) {
				return fail("changed", err)
			}
			return publicationResult{}, err
		}
		conversion, cancel := context.WithTimeout(ctx, 30*time.Second)
		md, err = article.MarkdownDocument(conversion, doc.Body, doc.Meta.Title, addr.URL, doc.Meta.Complexity, doc.Meta.Labels)
		expired := conversion.Err() != nil
		cancel()
		if err != nil || expired || len(md) == 0 {
			return fail("convert", errors.New("не удалось преобразовать статью в Markdown"))
		}
	}
	var incomplete bool
	if !w.LocalOnly {
		incomplete, err = downloadImages(ctx, s, j, c, addr, doc)
		if err != nil {
			return publicationResult{}, err
		}
	}
	if w.ImagesOnly {
		return publicationResult{}, s.FinishImages(ctx, j, incomplete)
	}
	if err := s.StageMarkdown(ctx, j, md, incomplete); err != nil {
		return publicationResult{}, err
	}
	id, err := s.Publish(ctx, j)
	return publicationResult{snapshot: id}, err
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

func downloadImages(ctx context.Context, s DownloadStore, j store.Publication, c *httpclient.Client, addr source.Address, doc *source.Document) (bool, error) {
	urls, _, _, skipped := imageSources(doc, addr.Adapter)
	budget := int64(64 << 20)
	var pending []string
	for _, url := range urls {
		n, err := s.CachedImage(ctx, j, article.ImageHash(url))
		if err != nil {
			return false, err
		}
		budget -= n
		if n == 0 {
			pending = append(pending, url)
		}
	}
	for _, url := range pending {
		if budget <= 0 {
			skipped++
			break
		}
		req := httpclient.Request{Kind: "img", URL: url, Address: addr, Attempt: 1, Gate: s.HTTPGate(j)}
		r, err := getWithSpacing(ctx, c, req, false, publicationClock(c))
		if err != nil && !siteError(err) {
			return false, err
		}
		if r.Status == 429 || r.Until > 0 {
			skipped++
			break
		}
		if err != nil || r.Status != 200 || int64(len(r.Body)) > budget {
			skipped++
			continue
		}
		if err := s.SaveImage(ctx, j, article.ImageHash(url), r.Body, r.MIME); err != nil {
			if errors.Is(err, store.ErrImageChanged) {
				skipped++
				continue
			}
			return false, err
		}
		budget -= int64(len(r.Body))
	}
	return skipped > 0, nil
}
