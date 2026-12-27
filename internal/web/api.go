package web

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

const (
	articlesAPIPath = "/api/v1/articles"
	maxArticleURLs  = 500
)

func apiJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func apiError(w http.ResponseWriter, status int, message string) {
	apiJSON(w, status, map[string]string{"error": message})
}

type articleInput struct {
	position int
	url      string
}

func articleInputs(kind string, body []byte) ([]articleInput, bool) {
	var inputs []articleInput
	if kind == "application/json" {
		// Check the whole document, but only allocate entries up to the batch limit.
		dec := json.NewDecoder(bytes.NewReader(body))
		start, err := dec.Token()
		if err != nil || start != json.Delim('[') || !json.Valid(body) {
			return nil, false
		}
		for dec.More() && len(inputs) <= maxArticleURLs {
			token, err := dec.Token()
			raw, ok := token.(string)
			if err != nil || !ok {
				return nil, false
			}
			inputs = append(inputs, articleInput{len(inputs) + 1, raw})
		}
	} else {
		line := 0
		for raw := range strings.Lines(string(body)) {
			line++
			raw = strings.TrimSpace(raw)
			if raw == "" || strings.HasPrefix(raw, "#") {
				continue
			}
			inputs = append(inputs, articleInput{line, raw})
			if len(inputs) > maxArticleURLs {
				break
			}
		}
	}
	return inputs, true
}

type articleResult struct {
	Position int              `json:"position"`
	Status   string           `json:"status"`
	ID       source.ArticleID `json:"id,omitempty"`
}

type articleReport struct {
	Added    int             `json:"added"`
	Existing int             `json:"existing"`
	Invalid  int             `json:"invalid"`
	Results  []articleResult `json:"results"`
}

func (o *RequestObservation) articleCounts(added, existing, rejected int) {
	o.Added, o.Existing, o.Rejected = new(added), new(existing), new(rejected)
	switch {
	case added+existing == 0:
		o.Outcome = "rejected"
	case rejected > 0:
		o.Outcome = "partial"
	case added > 0:
		o.Outcome = "added"
	default:
		o.Outcome = "existing"
	}
}

func (s *Server) addArticlesAPI(w http.ResponseWriter, r *http.Request) {
	if r.URL.RawQuery != "" {
		apiError(w, 400, "Параметры запроса не поддерживаются")
		return
	}
	values := r.Header.Values("Afterlink-Allow-Generic")
	allowGeneric := len(values) == 1 && values[0] == "1"
	if len(values) != 0 && !allowGeneric {
		apiError(w, 400, "Укажите Afterlink-Allow-Generic: 1 один раз или не передавайте заголовок")
		return
	}
	// Neither type can be sent by a cross-origin HTML form. Never sniff the body.
	kind, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || len(r.Header.Values("Content-Type")) != 1 || (kind != "application/json" && kind != "text/uri-list") ||
		(params["charset"] != "" && !strings.EqualFold(params["charset"], "utf-8")) {
		apiError(w, 415, "Укажите application/json или text/uri-list в UTF-8")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(bodyWriter(w), r.Body, 1<<20))
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		apiError(w, 413, "Тело запроса больше 1 МиБ")
		return
	}
	if err != nil || !utf8.Valid(body) {
		apiError(w, 400, "Не удалось прочитать список в UTF-8")
		return
	}
	inputs, ok := articleInputs(kind, body)
	if !ok || len(inputs) == 0 {
		apiError(w, 400, "Нужен непустой массив строк JSON или список URL по одному на строку")
		return
	}
	if len(inputs) > maxArticleURLs {
		apiError(w, 413, fmt.Sprintf("За один запрос можно добавить не более %d ссылок", maxArticleURLs))
		return
	}
	report := articleReport{Results: make([]articleResult, len(inputs))}
	var addresses []source.Address
	var valid []*articleResult
	for i, input := range inputs {
		report.Results[i].Position = input.position
		addr, err := source.Resolve(input.url)
		if err != nil || !allowGeneric && addr.IsGeneric() {
			report.Results[i].Status = "invalid"
			report.Invalid++
			continue
		}
		addresses = append(addresses, addr)
		valid = append(valid, &report.Results[i])
	}
	if len(addresses) == 0 {
		observation(r).articleCounts(0, 0, report.Invalid)
		apiJSON(w, 422, report)
		return
	}
	saved, err := s.intake.AddArticles(r.Context(), addresses, s.now().UnixMilli())
	switch {
	case errors.Is(err, store.ErrConflict):
		apiError(w, 409, "Конфликт данных статьи")
		return
	case store.IsBusy(err):
		observation(r).Reason = "busy"
		apiError(w, 503, "Библиотека занята. Повторите попытку позже.")
		return
	case err != nil:
		apiError(w, 500, "Не удалось сохранить статьи")
		return
	}
	for i, item := range valid {
		item.ID = saved[i].ID
		if saved[i].Inserted {
			item.Status = "added"
			report.Added++
		} else {
			item.Status = "existing"
			report.Existing++
		}
	}
	observation(r).articleCounts(report.Added, report.Existing, report.Invalid)
	apiJSON(w, 200, report)
}
