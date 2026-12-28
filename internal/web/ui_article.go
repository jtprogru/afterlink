package web

import (
	"bytes"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jtprogru/afterlink/internal/article"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

type uiArticleMeta struct {
	Title, Author, Site, Complexity string
	Topics, Types                   []string
	Published                       *string
	ModifiedAt                      *int64
}

func articleMeta(m source.Metadata, site string) uiArticleMeta {
	v := uiArticleMeta{
		Title: m.Title, Author: strings.TrimSpace(m.Author), Site: site, Complexity: article.ComplexityLabel(m.Complexity),
		Topics: append([]string{}, source.Topics(site, m)...), Types: append([]string{}, source.PublicationTypes(site, m)...),
	}
	if published, _, _ := strings.Cut(m.PublishedAt, "T"); published != "" {
		v.Published = &published
	}
	if modified, err := time.Parse(time.RFC3339, m.ModifiedAt); err == nil {
		v.ModifiedAt = uiTime(modified.UnixMilli())
	}
	return v
}

type uiArticleVersion struct {
	ID, Title, Origin string
	CreatedAt         *int64
	HTMLSize, MDSize  int64
	HasMD             bool
}

func articleVersion(v store.Snapshot) uiArticleVersion {
	return uiArticleVersion{
		ID: uiID(v.ID), Title: v.Meta.Title, Origin: v.HTML.HTMLOrigin, CreatedAt: uiTime(v.CreatedAt),
		HTMLSize: v.HTML.Size, MDSize: v.MD.Size, HasMD: v.MD.ID != 0,
	}
}

func articleHistory(r *http.Request, history []store.Snapshot) ([]uiArticleVersion, uiPage, error) {
	start, end, p, err := uiBounds(r, "page", len(history))
	if err != nil {
		return nil, p, err
	}
	if q := r.URL.Query(); q.Has("snapshot") {
		id, ok := articleNumber(q.Get("snapshot"))
		if !ok {
			return nil, p, store.ErrInvalid
		}
		index := slices.IndexFunc(history, func(v store.Snapshot) bool { return v.ID == id })
		if index < 0 {
			return nil, p, store.ErrNotFound
		}
		start = index / p.Size * p.Size
		end = min(start+p.Size, len(history))
		p.Page = start/p.Size + 1
		p.HasNext = end < len(history)
	}
	versions := make([]uiArticleVersion, 0, end-start)
	for _, v := range history[start:end] {
		versions = append(versions, articleVersion(v))
	}
	return versions, p, nil
}

func (s *Server) uiArticle(r *http.Request, name string, data any) (any, error) {
	if name == "reader" {
		p := data.(readerPage)
		// Content создаёт только article.Reader после проверки файла и извлечения статьи.
		return map[string]any{
			"Meta": articleMeta(p.Meta, p.Site), "Original": p.Original, "CardURL": p.CardURL,
			"Version": articleVersion(p.Snapshot), "Current": p.Current, "Content": p.Content, "Prefix": p.Prefix,
		}, nil
	}
	p := data.(articlePage)
	history, paging, err := articleHistory(r, p.History)
	if err != nil {
		return nil, err
	}
	var current *uiArticleVersion
	if p.Current.ID != 0 {
		v := articleVersion(p.Current)
		current = &v
	}
	subs := make([]uiCatalogSubscription, len(p.Subscriptions))
	for i, v := range p.Subscriptions {
		subs[i] = uiCatalogSubscription{ID: uiID(v.ID), Name: v.Name}
	}
	j := p.Latest
	var latest map[string]any
	if j.ID != 0 {
		latest = map[string]any{
			"ID": uiID(j.ID), "BatchID": uiID(j.BatchID), "State": p.State, "Label": p.StateLabel,
			"Stage": p.Stage, "Operation": p.Operation, "Attempts": j.Attempts,
			"UpdatedAt": uiTime(j.UpdatedAt), "NextAt": uiTime(j.NextAt), "Error": j.Error, "Warning": j.Warning,
			"ResumeUpload": j.ResumeUpload, "Intermediate": j.HTMLID != 0 && j.HTMLID != p.Current.HTML.ID,
		}
	}
	canQueue := s.processing != nil && !p.Changed && !p.Busy
	return map[string]any{
		"ID": string(p.ID), "Seq": uiID(p.Seq), "RequiresSeq": p.ExpectedSeq != 0, "Original": p.Address.URL,
		"Meta": articleMeta(p.Meta, p.Address.Adapter), "Origin": p.Origin, "Subscriptions": subs,
		"CreatedAt": uiTime(p.CreatedAt), "UpdatedAt": uiTime(p.UpdatedAt),
		"CheckedAt": p.CheckedAt, "UnavailableSince": p.UnavailableSince, "CheckError": p.CheckError,
		"Current": current, "History": history, "Paging": paging, "Status": p.Status, "StatusLabel": p.StatusLabel,
		"Changed": p.Changed, "BadHTML": p.BadHTML, "BadMD": p.BadMD, "MissingCopy": p.MissingCopy,
		"Latest": latest, "Busy": p.Busy, "SourceOnly": p.SourceOnly, "Error": p.Error,
		"RetryID": uiID(p.RetryID), "RetryStage": p.RetryStageLabel, "RetryError": p.RetryError,
		"Heartbeat": p.Heartbeat, "NoSignal": s.store != nil && !p.WorkerRecent, "UploadImmediate": s.actions != nil,
		"CanProcess": canQueue && p.RetryID == 0 && p.Current.MD.ID == 0 && p.Status != "check",
		"CanRefresh": canQueue && (p.MissingCopy || current != nil || p.Status == "check" || j.State == "failed"),
		"CanRebuild": canQueue && current != nil && !p.BadHTML, "CanRetry": canQueue && p.RetryID != 0,
		"CanUpload": s.processing != nil && !p.Changed && (!p.Busy || j.ResumeUpload), "CanDelete": p.CanDelete,
	}, nil
}

func (s *Server) browserHTMLFailure(w http.ResponseWriter, r *http.Request, raw []byte, err error) {
	var code, message string
	switch {
	case errors.Is(err, source.ErrHTML):
		code, message = "html_format", "Выберите страницу, сохранённую как «Только HTML», а не архив или текстовый файл."
		mime := http.DetectContentType(raw)
		// ZIP и gzip распознаёт DetectContentType, RAR и 7z попадают в octet-stream.
		text := strings.HasPrefix(mime, "text/") || mime == "application/octet-stream" &&
			!bytes.HasPrefix(raw, []byte("Rar!")) && !bytes.HasPrefix(raw, []byte("7z\xbc\xaf"))
		if text && !utf8.Valid(raw) {
			code, message = "html_utf8", "Файл содержит неверные байты UTF-8. Сохраните страницу в кодировке UTF-8."
		}
	case errors.Is(err, source.ErrHTMLLimit):
		code, message = "html_limit", "Превышен предел размера или сложности HTML. Сохраните страницу без дополнительных данных."
	case errors.Is(err, source.ErrMismatchedID), errors.Is(err, source.ErrToptalID):
		code, message = "html_mismatch", "Адрес или ID в HTML не совпадает с этой статьёй. Проверьте выбранный файл."
	case errors.Is(err, source.ErrUnverifiedID):
		code, message = "html_unverified", "В HTML не удалось подтвердить адрес или ID статьи. Сохраните страницу целиком."
	case errors.Is(err, source.ErrEmptyBody):
		code, message = "html_empty", "Текст статьи пуст. Сохраните страницу после полной загрузки."
	case errors.Is(err, source.ErrAmbiguousTitle):
		code, message = "html_empty", "Не удалось однозначно определить заголовок статьи."
	case errors.Is(err, source.ErrAmbiguousArticle):
		code, message = "html_empty", "В HTML несколько статей. Не удалось однозначно определить основной текст статьи."
	case errors.Is(err, source.ErrNoContent):
		code, message = "html_empty", "Не найден заголовок или текст статьи. Сохраните страницу после полной загрузки."
	case errors.Is(err, source.ErrPaywall):
		code, message = "html_restricted", "Доступ ограничен. Выберите доступную вам полную версию статьи."
	default:
		s.problem(w, r, 500, "Не удалось проверить файл.")
		return
	}
	observation(r).Reason = code
	if isUI(r) {
		uiError(w, 422, code, message)
		return
	}
	s.problem(w, r, 422, message)
}
