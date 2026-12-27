package worker

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/jtprogru/afterlink/internal/archive"
	"github.com/jtprogru/afterlink/internal/article"
	"github.com/jtprogru/afterlink/internal/httpclient"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
	"golang.org/x/net/html"
)

func imageSources(doc *source.Document, addr source.Address) (urls []string, found, duplicates, skipped int) {
	var withSource int
	for n := range doc.Body.Descendants() {
		if n.Type != html.ElementNode || n.Data != "img" || n.Namespace != "" {
			continue
		}
		found++
		for _, a := range n.Attr {
			if a.Key == "src" && a.Val != "" {
				withSource++
				break
			}
		}
	}
	all := article.Images(doc.Body)
	duplicates = withSource - len(all)
	for _, raw := range all {
		if len(urls) == 100 {
			break
		}
		if _, err := httpclient.ValidateImageURL(addr, raw); err == nil {
			urls = append(urls, raw)
		}
	}
	return urls, found, duplicates, found - duplicates - len(urls)
}

func (t *task) images(ctx context.Context, doc *source.Document, stage string) (string, error) {
	started := time.Now()
	t.result.stage = "images"
	if err := t.s.Stage(ctx, t.j, stage, t.now); err != nil {
		return "", err
	}
	urls, found, duplicates, skipped := imageSources(doc, t.j.Address)
	if found == 0 {
		t.log.Debug("Нет изображений для загрузки", "event", "job.stage", "stage", "images", "found", 0, "duration_ms", time.Since(started).Milliseconds())
		return "", nil
	}
	var pending []string
	var cached int
	budget := 64 << 20
	// Count every verified cached file before spending the remaining budget.
	for _, raw := range urls {
		img, mime, err := store.JobImage(ctx, t.s.DB, t.j, article.ImageHash(raw))
		if err == nil {
			data, err := archive.ReadVerified(ctx, t.s.Dir, img)
			if err != nil && !archive.Damaged(err) {
				return "", err
			}
			if err == nil && http.DetectContentType(data) == mime {
				budget -= len(data)
				cached++
				continue
			}
		} else if !errors.Is(err, store.ErrNotFound) {
			return "", err
		}
		pending = append(pending, raw)
	}
	var saved, failed int
	var limited bool
	for i, raw := range pending {
		if budget <= 0 {
			break
		}
		t.log.Debug("Загрузка изображения", "event", "job.stage", "stage", "images", "image_no", i+1, "total", len(pending))
		r, err := t.get(ctx, "img", raw)
		if err != nil && !siteError(err) {
			return "", err
		}
		if r.Until > 0 || r.Status == 429 {
			limited = true
			if r.Status == 429 {
				failed++
			}
			break
		}
		if err != nil || r.Status != 200 || len(r.Body) > budget {
			failed++
			continue
		}
		img, err := archive.Put(ctx, t.s.Dir, t.j.ArticleID, "img", "", r.Body)
		if err != nil {
			return "", err
		}
		if err = t.s.BindImage(ctx, t.j, article.ImageHash(raw), img, r.MIME, t.now); err != nil {
			return "", err
		}
		budget -= len(r.Body)
		saved++
	}
	left := len(pending) - saved - failed
	t.result.incomplete = skipped+failed+left > 0
	t.log.Info("Итог загрузки изображений", "event", "job.stage", "stage", "images", "duration_ms", time.Since(started).Milliseconds(),
		"found", found, "duplicates", duplicates, "skipped", skipped, "cached", cached, "downloaded", saved, "failed", failed, "left", left)
	if limited {
		return "Загрузка изображений прервана из-за лимита HTTP. Повторите позже.", nil
	}
	if t.result.incomplete {
		return "Не все изображения скачаны. Можно дозагрузить позже.", nil
	}
	return "", nil
}
