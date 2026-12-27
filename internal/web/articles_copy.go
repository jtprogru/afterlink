package web

import (
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"strconv"
	"strings"

	"github.com/jtprogru/afterlink/internal/article"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

func (s *Server) articleCopy(w http.ResponseWriter, r *http.Request) {
	if isUI(r) && !onlyFields(r.URL.Query(), "snapshot_id") {
		s.fail(w, r, store.ErrInvalid)
		return
	}
	id, err := source.ParseArticleID(r.PathValue("id"))
	if err != nil {
		s.fail(w, r, store.ErrNotFound)
		return
	}
	var selected int64
	if raw := r.PathValue("snapshot_id"); raw != "" {
		n, ok := articleNumber(raw)
		if !ok {
			s.fail(w, r, store.ErrNotFound)
			return
		}
		selected = n
	}
	expected, err := expectedSnapshot(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	obs := observation(r)
	format := r.PathValue("fmt")
	for {
		v, err := s.reader.Snapshot(ctx, id, selected)
		obs.SnapshotID = v.ID
		if errors.Is(err, store.ErrConflict) {
			if r.PathValue("name") != "" {
				err = store.ErrNotFound
			} else {
				obs.Reason = "artifact_damaged"
			}
		}
		if err != nil {
			s.fail(w, r, err)
			return
		}
		if expected != 0 && expected != v.ID {
			if _, err = s.reader.Snapshot(ctx, id, expected); err != nil {
				s.fail(w, r, err)
				return
			}
			obs.Reason = "snapshot_changed"
			s.problem(w, r, 409, "Редакция изменилась, повторите поиск.")
			return
		}
		if name := r.PathValue("name"); name != "" {
			obs.Format = "img"
			s.articleAsset(w, r, v, name)
			return
		}
		a := v.HTML
		switch format {
		case "", "html":
			obs.Format = "html"
		case "md":
			obs.Format = "md"
			if v.MD.ID == 0 {
				s.fail(w, r, store.ErrNotFound)
				return
			}
			a = v.MD
		default:
			s.fail(w, r, store.ErrNotFound)
			return
		}
		data, err := s.reader.ReadArtifact(ctx, a)
		if err != nil {
			if !damaged(err) {
				s.fail(w, r, err)
				return
			}
			if selected == 0 && s.store != nil && !isUI(r) && !apiOnly {
				err = s.store.MarkCorrupt(ctx, id, v.ID)
				if errors.Is(err, store.ErrConflict) {
					continue
				}
				if err != nil {
					s.fail(w, r, err)
					return
				}
			}
			obs.Reason = "artifact_damaged"
			s.problem(w, r, 409, "Файл отсутствует или повреждён.")
			return
		}
		if format == "" {
			s.articleReader(w, r, v, data, expected)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s.%s"`, id, format))
		writeArticleBytes(w, r, data)
		return
	}
}

func writeArticleBytes(w http.ResponseWriter, r *http.Request, data []byte) {
	observation(r).Outcome = "served"
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	if r.Method != http.MethodHead {
		_, _ = w.Write(data)
	}
}

func (s *Server) articleAsset(w http.ResponseWriter, r *http.Request, v store.Snapshot, name string) {
	h := v.HTML
	prefix, hash, ok := strings.Cut(name, ".")
	if h.Kind != "html" || h.Validate() != nil || !ok || prefix != strconv.FormatInt(h.ID, 10) || len(hash) != 64 {
		s.fail(w, r, store.ErrNotFound)
		return
	}
	data, mime, err := s.reader.ReadImage(r.Context(), v.ArticleID, v.ID, hash)
	if err != nil && !damaged(err) {
		s.fail(w, r, err)
		return
	}
	if err != nil || http.DetectContentType(data) != mime {
		s.fail(w, r, store.ErrNotFound)
		return
	}
	w.Header().Set("Content-Type", mime)
	writeArticleBytes(w, r, data)
}

type readerPage struct {
	store.Snapshot
	Content                         template.HTML
	Prefix, Original, Site, CardURL string
	Current                         bool
}

func (s *Server) articleReader(w http.ResponseWriter, r *http.Request, v store.Snapshot, raw []byte, expected int64) {
	ctx := r.Context()
	addr, current, _, err := s.reader.ArticleTarget(ctx, v.ArticleID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	doc, err := source.Extract(ctx, addr, raw)
	if err != nil {
		s.problem(w, r, 409, "Не удалось извлечь статью из сохранённого HTML.")
		return
	}
	hashes, err := s.reader.ImageHashes(ctx, v.HTML)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	prefix := strings.TrimSuffix(r.URL.Path, "/read")
	if isUI(r) {
		// Изображения и вложения относятся к прочитанной версии даже после публикации новой.
		prefix = fmt.Sprintf("%s/articles/%s/snapshots/%d", uiPrefix, v.ArticleID, v.ID)
	}
	assets := make(map[string]string)
	for _, url := range article.Images(doc.Body) {
		hash := article.ImageHash(url)
		if hashes[hash] {
			assets[url] = fmt.Sprintf("%s/assets/%d.%s", prefix, v.HTML.ID, hash)
		}
	}
	content, err := article.Reader(doc.Body, assets)
	if err != nil {
		s.problem(w, r, 409, "Не удалось отобразить локальную копию.")
		return
	}
	card := "/articles/" + string(v.ArticleID)
	if expected != 0 {
		_, current, _, err := s.reader.ArticleTarget(ctx, v.ArticleID)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		if current != expected {
			observation(r).Reason = "snapshot_changed"
			s.problem(w, r, 409, "Редакция изменилась, повторите поиск.")
			return
		}
		card = withSnapshot(card, expected)
		if !isUI(r) {
			prefix += fmt.Sprintf("/snapshots/%d", v.ID)
		}
	}
	if v.Meta.Title == "" {
		v.Meta.Title = doc.Meta.Title
	}
	p := readerPage{Snapshot: v, Content: content, Prefix: prefix, Original: addr.URL, Site: addr.Adapter, Current: v.ID == current, CardURL: withReturn(card, back(r))}
	observation(r).Outcome = "served"
	s.render(w, r, 200, "reader", v.Meta.Title, p)
}
