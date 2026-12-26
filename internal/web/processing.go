package web

import (
	"crypto/hmac"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

func (s *Server) processingRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /processing", func(w http.ResponseWriter, r *http.Request) {
		s.processingPage(w, r, 200, r.URL.Query(), s.now().UnixMilli())
	})
	mux.HandleFunc("POST /processing/batches", s.startBatch)
	for _, action := range []string{"pause", "resume", "stop"} {
		mux.HandleFunc("POST /processing/batches/{id}/"+action, func(w http.ResponseWriter, r *http.Request) {
			id, ok := articleNumber(r.PathValue("id"))
			if !ok {
				s.fail(w, r, store.ErrNotFound)
				return
			}
			if !onlyFields(r.PostForm, "csrf") {
				s.fail(w, r, store.ErrInvalid)
				return
			}
			if err := s.store.ControlBatch(r.Context(), id, action, s.now().UnixMilli()); err != nil {
				s.fail(w, r, err)
				return
			}
			s.redirect(w, r, fmt.Sprintf("/processing#batch-%d", id), "")
		})
	}
	mux.HandleFunc("POST /processing/schedule", s.enableSchedule)
	mux.HandleFunc("POST /processing/schedule/disable", func(w http.ResponseWriter, r *http.Request) {
		id, ok := articleNumber(r.PostForm.Get("schedule_id"))
		if !ok || !onlyFields(r.PostForm, "csrf", "schedule_id") {
			s.fail(w, r, store.ErrInvalid)
			return
		}
		if err := s.store.DisableSchedule(r.Context(), id); err != nil {
			s.fail(w, r, err)
			return
		}
		s.redirect(w, r, "/processing", "Расписание выключено")
	})
}

type processingView struct {
	store.Processing
	Limit, Expected, Estimate string
	Plan                      store.Schedule
	Checked, Conflict         bool
	Zones                     []string
	Stages                    map[string]string
}

var processingLabels = map[string]string{
	"single": "Точечная обработка вручную", "manual": "Вручную", "retry": "Повтор ошибок", "timer": "По расписанию",
	"active": "Активна", "paused": "На паузе", "stopped": "Остановлена пользователем",
	"queued": "В очереди", "running": "В работе", "retry_wait": "Ждёт повтора", "succeeded": "Выполнено", "failed": "Ошибка", "cancelled": "Отменено",
	"process": "Обработка", "rebuild": "Пересборка Markdown", "refresh": "Обновление с сайта", "browser": "HTML из браузера", "images": "Дозагрузка изображений",
	"scheduled": "Запуск по расписанию", "catchup": "Догоняющий запуск", "overlap": "Пропуск: есть активная или приостановленная партия", "empty": "Нет новых ожидающих статей",
}

func (processingView) Label(code string) string { return processingLabels[code] }

func (processingView) Result(b store.Batch) string {
	switch {
	case b.State != "done":
		return processingLabels[b.State]
	case b.Failed == 0:
		return "Завершена без ошибок"
	case b.Succeeded > 0:
		return "Частичный успех"
	default:
		return "Завершена с ошибками"
	}
}

func scheduleFields(v url.Values) (store.Schedule, error) {
	period, err := strconv.ParseUint(v.Get("period"), 10, 63)
	if err != nil {
		return store.Schedule{}, store.ErrInvalid
	}
	cap, err := strconv.ParseUint(v.Get("cap"), 10, 63)
	if err != nil {
		return store.Schedule{}, store.ErrInvalid
	}
	return store.Schedule{Period: int64(period), Zone: v.Get("zone"), Cap: int64(cap)}, nil
}

func (s *Server) enableSchedule(w http.ResponseWriter, r *http.Request) {
	plan, err := scheduleFields(r.PostForm)
	if err != nil || !onlyFields(r.PostForm, "csrf", "period", "zone", "cap") {
		s.fail(w, r, store.ErrInvalid)
		return
	}
	if err = s.store.EnableSchedule(r.Context(), plan, s.now().UnixMilli()); err != nil {
		s.fail(w, r, err)
		return
	}
	s.redirect(w, r, "/processing", "Расписание включено")
}

func (s *Server) processingPage(w http.ResponseWriter, r *http.Request, status int, v url.Values, now int64) {
	if !onlyFields(v, "limit", "period", "zone", "cap") {
		s.fail(w, r, store.ErrInvalid)
		return
	}
	p := processingView{Limit: v.Get("limit"), Conflict: status == 409, Plan: store.Schedule{Period: 60, Zone: "UTC", Cap: 10}, Stages: articleStages}
	var limit uint64
	var err error
	if p.Limit != "" {
		limit, err = strconv.ParseUint(p.Limit, 10, 63)
		if err != nil || limit == 0 {
			s.fail(w, r, store.ErrInvalid)
			return
		}
	}
	if v.Has("period") || v.Has("zone") || v.Has("cap") {
		p.Plan, err = scheduleFields(v)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		if err = p.Plan.Plan(now); err != nil {
			s.fail(w, r, err)
			return
		}
		p.Checked = true
	}
	p.Processing, err = s.store.Processing(r.Context(), int64(limit), now)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if p.Schedule == nil {
		p.Zones = store.ScheduleZones()
	}
	if p.Preview.Count > 0 {
		p.Expected = s.confirmation(r, p.Preview.Count, p.Preview.Fingerprint)
		switch {
		case p.EstimateSeconds > 0:
			p.Estimate = fmt.Sprintf("По времени завершённых партий: около %d с, включая ожидание обработчика.", p.EstimateSeconds)
		case p.Preview.Mixed:
			p.Estimate = "Паузы зависят от источников."
		default:
			pauses := max(0, p.Preview.Requests-1)
			policy := s.client.Policy
			p.Estimate = fmt.Sprintf("Только обязательные паузы между запросами HTML: %g–%g с. Без переходов и изображений.", float64(pauses*policy.MinDelay.Milliseconds())/1000, float64(pauses*policy.MaxDelay.Milliseconds())/1000)
		}
	}
	s.render(w, r, status, "processing", "Обработка", p)
}

func (s *Server) confirmation(r *http.Request, count int64, digest string) string {
	return digest + "." + s.sign(r, fmt.Sprintf("waiting:%d:%s", count, digest))
}

func (s *Server) startBatch(w http.ResponseWriter, r *http.Request) {
	v := r.PostForm
	now := s.now().UnixMilli()
	var id int64
	var err error
	var preview url.Values
	switch v.Get("mode") {
	case "waiting":
		if !onlyFields(v, "csrf", "mode", "limit", "expected") {
			s.fail(w, r, store.ErrInvalid)
			return
		}
		count, ok := articleNumber(v.Get("limit"))
		if !ok {
			s.fail(w, r, store.ErrInvalid)
			return
		}
		preview = url.Values{"limit": {v.Get("limit")}}
		expected := v.Get("expected")
		digest, _, _ := strings.Cut(expected, ".")
		if len(digest) != 64 || !hmac.Equal([]byte(expected), []byte(s.confirmation(r, count, digest))) {
			err = store.ErrConflict
		} else {
			id, err = s.store.StartBatch(r.Context(), count, digest, now)
		}
	case "retry":
		if len(v) != 3 || len(v["mode"]) != 1 || !v.Has("retry") {
			s.fail(w, r, store.ErrInvalid)
			return
		}
		selected := make(map[source.ArticleID]int64)
		for _, value := range v["retry"] {
			key, number, _ := strings.Cut(value, ":")
			article, parseErr := source.ParseArticleID(key)
			job, ok := articleNumber(number)
			if parseErr != nil || !ok || selected[article] != 0 {
				s.fail(w, r, store.ErrInvalid)
				return
			}
			selected[article] = job
		}
		id, err = s.store.RetryBatch(r.Context(), selected, now)
	default:
		err = store.ErrInvalid
	}
	if errors.Is(err, store.ErrConflict) {
		s.processingPage(w, r, 409, preview, now)
		return
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.redirect(w, r, fmt.Sprintf("/processing#batch-%d", id), "Партия добавлена в очередь")
}
