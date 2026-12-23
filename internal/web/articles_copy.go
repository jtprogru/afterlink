package web

import (
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"strconv"
	"strings"

	"github.com/jtprogru/afterlink/internal/archive"
	"github.com/jtprogru/afterlink/internal/article"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

func (s *Server) articleCopy(w http.ResponseWriter, r *http.Request) {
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
	format := r.PathValue("fmt")
	for {
		v, err := store.GetSnapshot(ctx, s.store.DB, id, selected)
		if errors.Is(err, store.ErrConflict) && r.PathValue("name") != "" {
			err = store.ErrNotFound
		}
		if err != nil {
			s.fail(w, r, err)
			return
		}
		if expected != 0 && expected != v.ID {
			if _, err = store.GetSnapshot(ctx, s.store.DB, id, expected); err != nil {
				s.fail(w, r, err)
				return
			}
			s.problem(w, r, 409, "Редакция изменилась, повторите поиск.")
			return
		}
		if name := r.PathValue("name"); name != "" {
			s.articleAsset(w, r, v.HTML, name)
			return
		}
		a := v.HTML
		switch format {
		case "", "html":
		case "md":
			if v.MD.ID == 0 {
				s.fail(w, r, store.ErrNotFound)
				return
			}
			a = v.MD
		default:
			s.fail(w, r, store.ErrNotFound)
			return
		}
		data, err := archive.ReadVerified(ctx, s.store.Dir, a)
		if err != nil {
			if !archive.Damaged(err) {
				s.fail(w, r, err)
				return
			}
			if selected == 0 {
				err = s.store.MarkCorrupt(ctx, id, v.ID)
				if errors.Is(err, store.ErrConflict) {
					continue
				}
				if err != nil {
					s.fail(w, r, err)
					return
				}
			}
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
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	if r.Method != http.MethodHead {
		_, _ = w.Write(data)
	}
}

func (s *Server) articleAsset(w http.ResponseWriter, r *http.Request, h store.Artifact, name string) {
	prefix, hash, ok := strings.Cut(name, ".")
	if h.Kind != "html" || h.Validate() != nil || !ok || prefix != strconv.FormatInt(h.ID, 10) || len(hash) != 64 {
		s.fail(w, r, store.ErrNotFound)
		return
	}
	img, mime, err := store.JobImage(r.Context(), s.store.DB, store.Job{ArticleID: h.ArticleID, HTMLID: h.ID}, hash)
	if errors.Is(err, store.ErrInvalid) {
		err = store.ErrNotFound
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	data, err := archive.ReadVerified(r.Context(), s.store.Dir, img)
	if err != nil && !archive.Damaged(err) {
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
	Content                   template.HTML
	Prefix, Original, CardURL string
}

func (s *Server) articleReader(w http.ResponseWriter, r *http.Request, v store.Snapshot, raw []byte, expected int64) {
	ctx := r.Context()
	addr, _, _, err := s.store.ArticleTarget(ctx, v.ArticleID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	doc, err := source.Extract(ctx, addr, raw)
	if err != nil {
		s.problem(w, r, 409, "Не удалось извлечь статью из сохранённого HTML.")
		return
	}
	hashes, err := s.store.ImageHashes(ctx, v.HTML)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	prefix := strings.TrimSuffix(r.URL.Path, "/read")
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
		_, current, _, err := s.store.ArticleTarget(ctx, v.ArticleID)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		if current != expected {
			s.problem(w, r, 409, "Редакция изменилась, повторите поиск.")
			return
		}
		card = withSnapshot(card, expected)
		prefix += fmt.Sprintf("/snapshots/%d", v.ID)
	}
	if v.Meta.Title == "" {
		v.Meta.Title = doc.Meta.Title
	}
	p := readerPage{Snapshot: v, Content: content, Prefix: prefix, Original: addr.URL, CardURL: withReturn(card, back(r))}
	s.render(w, r, 200, "reader", v.Meta.Title, p)
}
