package web

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jtprogru/afterlink/internal/archive"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

func (s *Server) articlesRoutes(mux *http.ServeMux) {
	const path = "/articles/{id}"
	mux.HandleFunc("GET "+path, s.articleCard)
	mux.HandleFunc("POST "+path+"/jobs", s.articleJob)
	mux.HandleFunc("POST "+path+"/html", s.browserHTML)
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

func (s *Server) articleJob(w http.ResponseWriter, r *http.Request) {
	id, err := source.ParseArticleID(r.PathValue("id"))
	if err != nil {
		s.fail(w, r, store.ErrNotFound)
		return
	}
	expected, err := expectedSnapshot(r)
	v := r.PostForm
	mode := v.Get("mode")
	if err != nil || !onlyFields(v, "csrf", "return", "mode", "failed_job_id", "snapshot_id") {
		s.fail(w, r, store.ErrInvalid)
		return
	}
	var failed int64
	switch mode {
	case "retry":
		if v.Has("failed_job_id") {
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
	if err = s.store.EnqueueCard(r.Context(), id, mode, failed, expected, nil, s.now().UnixMilli()); err != nil {
		s.fail(w, r, err)
		return
	}
	s.redirect(w, r, withReturn(withSnapshot("/articles/"+string(id), expected), back(r)), "Задание в очереди")
}

func (s *Server) browserHTML(w http.ResponseWriter, r *http.Request) {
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
	addr, current, busy, err := s.store.ArticleTarget(ctx, id)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if expected != 0 && current != expected {
		s.problem(w, r, 409, "Редакция изменилась, повторите поиск.")
		return
	}
	if busy {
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
		s.problem(w, r, 422, "Выберите полный HTML этой статьи в кодировке UTF-8.")
		return
	}
	h, err := archive.Put(ctx, s.store.Dir, id, "html", "manual", raw)
	if err == nil {
		err = s.store.EnqueueCard(ctx, id, "browser", 0, expected, &h, s.now().UnixMilli())
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.redirect(w, r, withReturn(withSnapshot("/articles/"+string(id), expected), back(r)), "HTML передан на обработку")
}

type articlePage struct {
	store.ArticleCard
	BadHTML, BadMD, Changed, WorkerRecent, SourceOnly                          bool
	State, StateLabel, StatusLabel, Stage, RetryStageLabel, BackLabel, ReadURL string
	Operation, ModifiedAt, FilePrefix                                          string
	Expected                                                                   int64
}

var articleStages = map[string]string{
	"queued": "В очереди", "download": "Загрузка HTML", "verify": "Проверка HTML", "convert": "Создание Markdown",
	"illustrations": "Загрузка изображений", "images": "Дозагрузка изображений", "publish": "Публикация", "done": "Завершено",
}

func cardBackLabel(target string) string {
	path, _, _ := strings.Cut(target, "?")
	path, _, _ = strings.Cut(path, "#")
	switch path {
	case "/collection":
		return "В подборку"
	case "/inbox":
		return "К найденным статьям"
	case "/sources":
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
		c, err := s.store.Card(ctx, id)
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
		_, err = archive.ReadVerified(ctx, s.store.Dir, c.Current.HTML)
		if err != nil && !archive.Damaged(err) {
			s.fail(w, r, err)
			return
		}
		p.BadHTML = err != nil
		if c.Current.MD.ID != 0 {
			_, err = archive.ReadVerified(ctx, s.store.Dir, c.Current.MD)
			if err != nil && !archive.Damaged(err) {
				s.fail(w, r, err)
				return
			}
			p.BadMD = err != nil
		}
		if c.Status == "check" || !p.BadHTML && !p.BadMD {
			break
		}
		// Reload the projection after marking damage or losing a race to publication.
		if err = s.store.MarkCorrupt(ctx, id, c.Current.ID); err != nil && !errors.Is(err, store.ErrConflict) {
			s.fail(w, r, err)
			return
		}
	}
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
	p.BackLabel = cardBackLabel(back(r))
	p.FilePrefix = r.URL.Path
	if expected != 0 || searchReturn(r) {
		p.Expected = p.Current.ID
		p.FilePrefix += fmt.Sprintf("/snapshots/%d", p.Current.ID)
	}
	p.ReadURL = withSnapshot(r.URL.Path+"/read", p.Expected)
	title := p.Meta.Title
	if title == "" {
		title = "Статья · " + p.Address.Adapter + " · " + p.Address.ExternalKey
	}
	s.render(w, r, 200, "article", title, p)
}
