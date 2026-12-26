package worker

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"unicode/utf8"

	"github.com/jtprogru/afterlink/internal/archive"
	"github.com/jtprogru/afterlink/internal/article"
	"github.com/jtprogru/afterlink/internal/httpclient"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
	"golang.org/x/net/html"
)

func imageSources(doc *source.Document, adapter string) (urls []string, found, duplicates, skipped int) {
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
	hosts := source.ImageHosts(adapter)
	for _, raw := range all {
		if len(urls) == 100 {
			break
		}
		u, err := httpclient.ValidateURL(raw)
		if err == nil && utf8.RuneCountInString(raw) <= 4096 && slices.Contains(hosts, u.Host) {
			urls = append(urls, raw)
		}
	}
	return urls, found, duplicates, found - duplicates - len(urls)
}

func (t *task) images(ctx context.Context, doc *source.Document, stage string) (string, error) {
	if err := t.stage(ctx, stage); err != nil {
		return "", err
	}
	urls, found, duplicates, skipped := imageSources(doc, t.j.Address.Adapter)
	if found == 0 {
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
	t.log.Info("Изображения", "найдено", found, "повторов", duplicates, "пропущено", skipped, "локально", cached, "к загрузке", len(pending))
	var saved, failed int
	var limited bool
	for i, raw := range pending {
		if budget <= 0 {
			break
		}
		t.log.Info("Загрузка изображения", "номер", i+1, "всего", len(pending))
		r, err := t.get(ctx, "img", raw)
		if err != nil && !siteError(err) {
			return "", err
		}
		if r.Until > 0 || r.Status == 429 {
			t.log.Warn("Лимит HTTP для изображений", "номер", i+1, "статус", r.Status)
			limited = true
			if r.Status == 429 {
				failed++
			}
			break
		}
		if err != nil || r.Status != 200 || len(r.Body) > budget {
			t.log.Warn("Изображение пропущено", "номер", i+1, "статус", r.Status)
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
		t.log.Info("Изображение сохранено", "номер", i+1, "скачано", saved, "всего", len(pending))
	}
	left := len(pending) - saved - failed
	t.log.Info("Итог загрузки изображений", "скачано", saved, "ошибок", failed, "осталось", left, "локально", cached+saved)
	if limited {
		return "Загрузка изображений прервана из-за лимита HTTP. Повторите позже.", nil
	}
	if skipped+failed+left > 0 {
		return "Не все изображения скачаны. Можно дозагрузить позже.", nil
	}
	return "", nil
}
