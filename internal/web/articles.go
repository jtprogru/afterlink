package web

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jtprogru/afterlink/internal/archive"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

type cardActions interface {
	RequiresArticleSeq() bool
	QueueArticle(context.Context, source.ArticleID, string, int64, int64, ...int64) (int64, error)
	QueueRebuild(context.Context, source.ArticleID, int64, ...int64) (int64, error)
	SaveBrowserHTML(context.Context, source.ArticleID, int64, []byte, ...int64) (int64, error)
}

type articleDeleter interface {
	DeletionEnabled() bool
	DeleteArticle(ctx context.Context, id source.ArticleID, seq, expectedSnapshot, lastJob int64) error
}

func (s *Server) articlesRoutes(mux *http.ServeMux) {
	const path = "/articles/{id}"
	mux.HandleFunc("GET "+path, s.articleCard)
	for _, prefix := range []string{path, path + "/snapshots/{snapshot_id}"} {
		mux.HandleFunc("GET "+prefix+"/read", s.articleCopy)
		mux.HandleFunc("GET "+prefix+"/files/{fmt}", s.articleCopy)
		mux.HandleFunc("GET "+prefix+"/assets/{name}", s.articleCopy)
	}
}

func articleNumber(raw string) (int64, bool) {
	n, err := strconv.ParseInt(raw, 10, 64)
	return n, err == nil && n > 0 && strconv.FormatInt(n, 10) == raw
}

func articleNumberOrZero(raw string) (int64, bool) {
	if raw == "0" {
		return 0, true
	}
	return articleNumber(raw)
}

func searchReturn(r *http.Request) bool {
	path, _, _ := strings.Cut(back(r), "?")
	return path == "/search"
}

func withSnapshot(path string, expected int64) string {
	if expected == 0 {
		return path
	}
	return fmt.Sprintf("%s?snapshot_id=%d", path, expected)
}

func expectedSnapshot(r *http.Request) (int64, error) {
	fields := r.URL.Query()
	if r.Method == http.MethodPost {
		if isUI(r) {
			n, ok := articleNumberOrZero(r.PostForm.Get("snapshot_id"))
			if !ok || len(r.PostForm["snapshot_id"]) != 1 {
				return 0, store.ErrInvalid
			}
			return n, nil
		}
		fields = r.PostForm
	}
	values, ok := fields["snapshot_id"]
	if !ok {
		if r.Method == http.MethodPost && searchReturn(r) {
			return 0, store.ErrInvalid
		}
		return 0, nil
	}
	if len(values) != 1 || r.PathValue("snapshot_id") != "" || r.PathValue("fmt") != "" || r.PathValue("name") != "" {
		return 0, store.ErrInvalid
	}
	n, ok := articleNumber(values[0])
	if !ok {
		return 0, store.ErrInvalid
	}
	return n, nil
}

func (s *Server) requiresArticleSeq() bool {
	return s.deleter != nil || s.actions != nil && s.actions.RequiresArticleSeq()
}

func (s *Server) articleSeq(v url.Values) ([]int64, bool) {
	if !s.requiresArticleSeq() {
		return nil, !v.Has("seq")
	}
	seq, ok := articleNumber(v.Get("seq"))
	return []int64{seq}, ok
}

func (s *Server) enqueueCard(r *http.Request, id source.ArticleID, mode string, failed, expected int64, upload *store.Artifact) (int64, error) {
	enqueue := s.store.EnqueueCard
	if isUI(r) {
		enqueue = s.store.EnqueueCheckedCard
	}
	return enqueue(r.Context(), id, mode, failed, expected, upload, s.now().UnixMilli())
}

func (s *Server) articleJob(w http.ResponseWriter, r *http.Request) {
	id, err := source.ParseArticleID(r.PathValue("id"))
	if err != nil {
		s.fail(w, r, store.ErrNotFound)
		return
	}
	expected, err := expectedSnapshot(r)
	v := r.PostForm
	mode := v.Get("mode")
	seq, ok := s.articleSeq(v)
	if err != nil || !ok || !onlyFields(v, "csrf", "return", "mode", "failed_job_id", "snapshot_id", "seq") {
		s.fail(w, r, store.ErrInvalid)
		return
	}
	var failed int64
	switch mode {
	case "retry":
		if isUI(r) || v.Has("failed_job_id") {
			n, ok := articleNumber(v.Get("failed_job_id"))
			if !ok {
				s.fail(w, r, store.ErrInvalid)
				return
			}
			failed = n
		}
	case "process", "images", "rebuild", "refresh":
		if v.Has("failed_job_id") {
			s.fail(w, r, store.ErrInvalid)
			return
		}
	default:
		s.fail(w, r, store.ErrInvalid)
		return
	}
	obs := observation(r)
	obs.Mode = mode
	var jobID int64
	switch {
	case s.actions == nil:
		jobID, err = s.enqueueCard(r, id, mode, failed, expected, nil)
	case mode == "rebuild":
		jobID, err = s.actions.QueueRebuild(r.Context(), id, expected, seq...)
	default:
		jobID, err = s.actions.QueueArticle(r.Context(), id, mode, failed, expected, seq...)
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	obs.JobID, obs.Outcome = jobID, "queued"
	s.redirect(w, r, withReturn(withSnapshot("/articles/"+string(id), expected), back(r)), "Задание в очереди")
}

func (s *Server) deleteArticle(w http.ResponseWriter, r *http.Request) {
	id, err := source.ParseArticleID(r.PathValue("id"))
	if err != nil {
		s.fail(w, r, store.ErrNotFound)
		return
	}
	v := r.PostForm
	seq, seqOK := articleNumber(v.Get("seq"))
	snapshot, snapshotOK := articleNumberOrZero(v.Get("snapshot_id"))
	lastJob, jobOK := articleNumberOrZero(v.Get("last_job_id"))
	from, err := url.Parse(back(r))
	if err != nil || !seqOK || !snapshotOK || !jobOK || v.Get("confirm") != "1" ||
		!onlyFields(v, "csrf", "return", "confirm", "seq", "snapshot_id", "last_job_id") {
		s.fail(w, r, store.ErrInvalid)
		return
	}
	err = s.deleter.DeleteArticle(r.Context(), id, seq, snapshot, lastJob)
	if errors.Is(err, store.ErrCleanupPending) {
		observation(r).Outcome = "cleanup_pending"
		const message = "Ссылка удалена, но удаление файлов не подтверждено и будет продолжено при следующем запуске сервера."
		if isUI(r) {
			uiError(w, http.StatusServiceUnavailable, "cleanup_pending", message)
			return
		}
		s.problem(w, r, http.StatusServiceUnavailable, message)
		return
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	observation(r).Outcome = "deleted"
	target := "/catalog"
	if from.Path == target && from.Query().Get("missing") == "1" {
		target += "?missing=1"
	}
	s.redirect(w, r, target, "Статья удалена")
}

func (s *Server) browserHTML(w http.ResponseWriter, r *http.Request) {
	id, err := source.ParseArticleID(r.PathValue("id"))
	if err != nil {
		s.fail(w, r, store.ErrNotFound)
		return
	}
	expected, err := expectedSnapshot(r)
	seq, ok := s.articleSeq(r.PostForm)
	if err != nil || !ok {
		s.fail(w, r, store.ErrInvalid)
		return
	}
	obs := observation(r)
	obs.Mode = "browser"
	ctx := r.Context()
	addr, current, busy, err := s.reader.ArticleTarget(ctx, id)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if (isUI(r) || expected != 0 || s.actions != nil) && current != expected {
		obs.Reason = "snapshot_changed"
		s.problem(w, r, 409, "Редакция изменилась, откройте карточку заново.")
		return
	}
	if busy && s.actions == nil {
		s.problem(w, r, 409, "Дождитесь окончания обработки статьи.")
		return
	}
	// The shared POST parser already checked the multipart envelope and file size.
	file := r.MultipartForm.File["file"][0]
	f, err := file.Open()
	if err != nil {
		s.fail(w, r, err)
		return
	}
	raw := make([]byte, file.Size)
	_, err = io.ReadFull(f, raw)
	if err = errors.Join(err, f.Close()); err != nil {
		s.fail(w, r, err)
		return
	}
	if _, err = source.Extract(ctx, addr, raw); err != nil {
		s.browserHTMLFailure(w, r, raw, err)
		return
	}
	if s.actions != nil {
		version, err := s.actions.SaveBrowserHTML(ctx, id, expected, raw, seq...)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		obs.SnapshotID, obs.Outcome = version, "published"
		s.redirect(w, r, withReturn(withSnapshot("/articles/"+string(id), version), back(r)), "HTML и Markdown сохранены")
		return
	}
	var jobID int64
	h, err := archive.Put(ctx, s.store.Dir, id, "html", "manual", raw)
	if err == nil {
		jobID, err = s.enqueueCard(r, id, "browser", 0, expected, &h)
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	obs.JobID, obs.Outcome = jobID, "queued"
	s.redirect(w, r, withReturn(withSnapshot("/articles/"+string(id), expected), back(r)), "HTML передан на обработку")
}

type articlePage struct {
	store.ArticleCard
	BadHTML, BadMD, Changed, WorkerRecent, SourceOnly, CanDelete               bool
	State, StateLabel, StatusLabel, Stage, RetryStageLabel, BackLabel, ReadURL string
	Operation, ModifiedAt, FilePrefix                                          string
	Expected, ExpectedSeq                                                      int64
}

var articleStages = map[string]string{
	"queued": "В очереди", "download": "Загрузка HTML", "verify": "Проверка HTML", "convert": "Создание Markdown",
	"illustrations": "Загрузка изображений", "images": "Дозагрузка изображений", "publish": "Публикация", "done": "Завершено",
}

func (s *Server) cardBackLabel(target string) string {
	path, _, _ := strings.Cut(target, "?")
	path, _, _ = strings.Cut(path, "#")
	switch path {
	case "/collection":
		return "В подборку"
	case "/inbox":
		return "К найденным статьям"
	case "/sources":
		if s.direct != nil {
			return "К подпискам"
		}
		return "К источникам"
	case "/search":
		return "К результатам поиска"
	case "/processing":
		return "К обработке"
	case "/":
		return "К обзору"
	default:
		return "В каталог"
	}
}

func (s *Server) articleCard(w http.ResponseWriter, r *http.Request) {
	if isUI(r) && !onlyFields(r.URL.Query(), "snapshot_id", "page", "size", "snapshot") {
		s.fail(w, r, store.ErrInvalid)
		return
	}
	id, err := source.ParseArticleID(r.PathValue("id"))
	if err != nil {
		s.fail(w, r, store.ErrNotFound)
		return
	}
	expected, err := expectedSnapshot(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	var p articlePage
	for {
		c, err := s.reader.Card(ctx, id)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		p = articlePage{ArticleCard: c}
		if expected != 0 && expected != c.Current.ID {
			for _, v := range c.History {
				if v.ID == expected {
					p.Changed = true
					break
				}
			}
			if !p.Changed {
				s.fail(w, r, store.ErrNotFound)
				return
			}
		}
		if c.Current.ID == 0 {
			break
		}
		_, err = s.reader.ReadArtifact(ctx, c.Current.HTML)
		if err != nil && !damaged(err) {
			s.fail(w, r, err)
			return
		}
		p.BadHTML = err != nil
		if c.Current.MD.ID != 0 {
			_, err = s.reader.ReadArtifact(ctx, c.Current.MD)
			if err != nil && !damaged(err) {
				s.fail(w, r, err)
				return
			}
			p.BadMD = err != nil
		}
		if c.Status == "check" || !p.BadHTML && !p.BadMD {
			break
		}
		if s.store == nil || isUI(r) {
			p.Status = "check"
			break
		}
		// Reload the projection after marking damage or losing a race to publication.
		if err = s.store.MarkCorrupt(ctx, id, c.Current.ID); err != nil && !errors.Is(err, store.ErrConflict) {
			s.fail(w, r, err)
			return
		}
	}
	if s.requiresArticleSeq() {
		p.ExpectedSeq = p.Seq
	}
	p.CanDelete = s.deleter != nil && !p.Busy && !p.Changed
	j := p.Latest
	p.SourceOnly = p.ManualPair && j.Operation == "refresh" && j.State == "failed" && j.SourceFailure && j.HTMLID == 0
	p.State, p.StateLabel = j.State, processingLabels[j.State]
	if p.SourceOnly {
		p.State, p.StateLabel = "source-only", "Не удалось обновить"
	} else if p.Paused && j.State != "running" {
		p.State, p.StateLabel = "paused", catalogStates["paused"]
	}
	p.StatusLabel, p.Operation = catalogStates[p.Status], processingLabels[j.Operation]
	if modified, err := time.Parse(time.RFC3339, p.Meta.ModifiedAt); err == nil {
		p.ModifiedAt = modified.UTC().Format("02.01.2006 15:04 UTC")
	}
	p.Stage, p.RetryStageLabel = articleStages[j.Stage], articleStages[p.RetryStage]
	p.WorkerRecent = p.Heartbeat != nil && *p.Heartbeat > s.now().Add(-30*time.Second).UnixMilli()
	p.BackLabel = s.cardBackLabel(back(r))
	p.FilePrefix = r.URL.Path
	if expected != 0 || searchReturn(r) || s.actions != nil && p.Current.ID != 0 {
		p.Expected = p.Current.ID
		p.FilePrefix += fmt.Sprintf("/snapshots/%d", p.Current.ID)
	}
	p.ReadURL = withSnapshot(r.URL.Path+"/read", p.Expected)
	title := p.Meta.Title
	if isUI(r) && strings.TrimSpace(title) == "" {
		title = "Статья №" + uiID(p.Seq)
		p.Meta.Title = title
	} else if title == "" {
		title = "Статья · " + p.Address.Adapter + " · " + p.Address.ExternalKey
	}
	obs := observation(r)
	obs.SnapshotID = p.Current.ID
	if p.BadHTML || p.BadMD {
		obs.Reason = "artifact_damaged"
	}
	s.render(w, r, 200, "article", title, p)
}
