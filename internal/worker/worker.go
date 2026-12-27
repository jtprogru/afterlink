package worker

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jtprogru/afterlink/internal/archive"
	"github.com/jtprogru/afterlink/internal/search"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

type task struct {
	*Worker
	j   store.Job
	log *slog.Logger
}

func (t *task) stage(ctx context.Context, stage string) error {
	t.j.Stage = stage
	return t.s.Stage(ctx, t.j, stage, t.now)
}

func (t *task) fail(ctx context.Context, reason string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return "Ошибка: " + reason, t.s.Fail(ctx, t.j, reason, false, t.now)
}

func (t *task) process(ctx context.Context) (string, error) {
	var h store.Artifact
	var raw []byte
	var err error
	local := t.j.HTMLID != 0
	if local {
		if err = t.stage(ctx, "verify"); err != nil {
			return "", err
		}
		h, err = store.ArtifactByID(ctx, t.s.DB, t.j.ArticleID, t.j.HTMLID)
		if err != nil {
			return "", err
		}
		if h.Kind != "html" {
			return "", store.ErrInvalid
		}
		raw, err = archive.ReadVerified(ctx, t.s.Dir, h)
		if err != nil {
			if !archive.Damaged(err) {
				return "", err
			}
			const reason = "HTML недоступен. Обновите статью с сайта"
			return "Ошибка: " + reason, t.s.FailCorrupt(ctx, t.j, reason, t.now)
		}
	} else {
		if t.j.Operation != "process" && t.j.Operation != "refresh" {
			return t.fail(ctx, "Сначала загрузите HTML статьи")
		}
		var result string
		raw, result, err = t.download(ctx)
		if err != nil || result != "" {
			return result, err
		}
	}
	doc, err := source.Extract(ctx, t.j.Address, raw)
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if local {
			return t.fail(ctx, err.Error())
		}
		return t.reject(ctx, err.Error(), errors.Is(err, source.ErrPaywall), false, 0)
	}
	if !local {
		if err = t.s.RecordCheck(ctx, t.j, "", false, t.now); err != nil {
			return "", err
		}
		h, err = archive.Put(ctx, t.s.Dir, t.j.ArticleID, "html", "auto", raw)
		if err != nil {
			return "", err
		}
	}
	if t.j.Operation == "images" {
		warning, err := t.images(ctx, doc, "images")
		if err != nil {
			return "", err
		}
		if err = t.s.FinishImages(ctx, t.j, warning, t.now); err != nil {
			return "", err
		}
		t.j.Stage = "done"
		if warning != "" {
			return warning, nil
		}
		return "Загрузка изображений завершена", nil
	}
	if err = t.s.Checkpoint(ctx, &t.j, h, doc.Meta, t.now); err != nil {
		return "", err
	}
	conversion, cancel := context.WithTimeout(ctx, 30*time.Second)
	md, err := t.convert(conversion, doc, t.j.Address.URL)
	expired := conversion.Err() != nil
	cancel()
	if expired || err != nil || len(bytes.TrimSpace(md)) == 0 {
		return t.fail(ctx, "Не удалось преобразовать статью в Markdown")
	}
	var warning string
	// Для произвольного HTML из файла обращения к внешним хостам — только по явной дозагрузке.
	manualGeneric := h.HTMLOrigin == "manual" && t.j.Address.IsGeneric()
	if t.j.Operation != "rebuild" && !manualGeneric {
		warning, err = t.images(ctx, doc, "illustrations")
		if err != nil {
			return "", err
		}
	}
	if err = t.stage(ctx, "publish"); err != nil {
		return "", err
	}
	m, err := archive.Put(ctx, t.s.Dir, t.j.ArticleID, "md", "", md)
	if err != nil {
		return "", err
	}
	// Put already re-read the Markdown. The HTML may have changed during conversion.
	if _, err = archive.ReadVerified(ctx, t.s.Dir, h); err != nil {
		return "", err
	}
	if err = t.s.Publish(ctx, t.j, m, doc.Meta, warning, t.now); err != nil {
		return "", err
	}
	t.j.Stage = "done"
	if err = search.Notify(ctx, t.s, t.j.ArticleID); err != nil {
		t.log.Warn("Индекс не обновлён; выполните search update")
	}
	result := fmt.Sprintf("Готово: HTML %d байт, Markdown %d байт", h.Size, m.Size)
	if warning != "" {
		result += ". " + warning
	}
	return result, nil
}
