package worker

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jtprogru/afterlink/internal/archive"
	"github.com/jtprogru/afterlink/internal/logging"
	"github.com/jtprogru/afterlink/internal/search"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

type task struct {
	*Worker
	j      store.Job
	log    *slog.Logger
	result publicationResult
}

func (t *task) startStage(ctx context.Context, name string) func(...slog.Attr) {
	t.result.stage = name
	started := time.Now()
	return func(attrs ...slog.Attr) {
		if t.log.Enabled(ctx, slog.LevelDebug) {
			attrs = append(attrs, slog.String("event", "job.stage"), slog.String("stage", name),
				slog.Int64("duration_ms", time.Since(started).Milliseconds()))
			t.log.LogAttrs(ctx, slog.LevelDebug, "Этап обработки задания", attrs...)
		}
	}
}

func (t *task) failed(reason, code string, err error) (string, error) {
	if err != nil {
		t.result.stage = "fail"
		return "", err
	}
	t.result.outcome, t.result.reason = jobFailed, code
	return "Ошибка: " + reason, nil
}

func (t *task) fail(ctx context.Context, reason, code string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return t.failed(reason, code, t.s.Fail(ctx, t.j, reason, false, t.now))
}

func (t *task) process(ctx context.Context) (string, error) {
	endStage := t.startStage(ctx, "load")
	var h store.Artifact
	var raw []byte
	var err error
	local := t.j.HTMLID != 0
	if local {
		if err = t.s.Stage(ctx, t.j, "verify", t.now); err != nil {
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
			return t.failed(reason, "corrupt", t.s.FailCorrupt(ctx, t.j, reason, t.now))
		}
		endStage(slog.String("source", "local"), slog.Int("bytes", len(raw)))
	} else {
		if t.j.Operation != "process" && t.j.Operation != "refresh" {
			return t.fail(ctx, "Сначала загрузите HTML статьи", "corrupt")
		}
		endStage(slog.String("source", "site"))
		endStage = t.startStage(ctx, "fetch")
		var result string
		raw, result, err = t.download(ctx)
		endStage(slog.Int("redirects", t.j.RedirectHops), slog.Int("bytes", len(raw)))
		if err != nil || t.result.outcome != "" {
			return result, err
		}
	}
	endStage = t.startStage(ctx, "extract")
	doc, err := source.Extract(ctx, t.j.Address, raw)
	endStage()
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if local {
			return t.fail(ctx, err.Error(), "extract")
		}
		return t.reject(ctx, err.Error(), "extract", errors.Is(err, source.ErrPaywall), false, 0)
	}
	endStage = t.startStage(ctx, "checkpoint")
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
			t.result.stage = "finish_images"
			return "", err
		}
		t.result.outcome = jobImagesDone
		if warning != "" {
			return warning, nil
		}
		return "Загрузка изображений завершена", nil
	}
	if err = t.s.Checkpoint(ctx, &t.j, h, doc.Meta, t.now); err != nil {
		return "", err
	}
	endStage()
	endStage = t.startStage(ctx, "convert")
	conversion, cancel := context.WithTimeout(ctx, 30*time.Second)
	md, err := t.convert(conversion, doc, t.j.Address.URL)
	expired := conversion.Err() != nil
	cancel()
	endStage(slog.Int("bytes", len(md)))
	if expired || err != nil || len(bytes.TrimSpace(md)) == 0 {
		return t.fail(ctx, "Не удалось преобразовать статью в Markdown", "convert")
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
	endStage = t.startStage(ctx, "stage_markdown")
	if err = t.s.Stage(ctx, t.j, "publish", t.now); err != nil {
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
	endStage(slog.Int("bytes", len(md)))
	endStage = t.startStage(ctx, "publish")
	t.result.snapshot, err = t.s.PublishSnapshot(ctx, t.j, m, doc.Meta, warning, t.now)
	endStage()
	if err != nil {
		return "", err
	}
	t.result.outcome = jobPublished
	if err = search.Notify(ctx, t.s, t.j.ArticleID); err != nil {
		logging.From(ctx).Warn("Индекс не обновлён; выполните search update", "component", "indexer", "event", "index.failed",
			"stage", "notify", "snapshot_id", t.result.snapshot)
	}
	result := fmt.Sprintf("Готово: HTML %d байт, Markdown %d байт", h.Size, m.Size)
	if warning != "" {
		result += ". " + warning
	}
	return result, nil
}
