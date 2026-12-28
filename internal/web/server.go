package web

import (
	"crypto/rand"
	"errors"
	"html/template"
	"io"
	"io/fs"
	"net/http"
	"net/netip"
	"os"
	"strings"
	"time"

	"github.com/jtprogru/afterlink/internal/httpclient"
	"github.com/jtprogru/afterlink/internal/store"
)

// UIMode describes the HTTP surface compiled into this binary.
func UIMode() string {
	if apiOnly {
		return "ui_api"
	}
	return "embedded"
}

type Server struct {
	reader        Reader
	inboxReader   inboxReader
	intake        Intake
	reactions     inboxReactions
	direct        DirectFeeds
	sections      sectionStore
	simulated     bool
	installed     bool
	processing    processingStore
	actions       cardActions
	deleter       articleDeleter
	workerEnabled bool
	store         *store.Store
	client        *httpclient.Client
	now           func() time.Time
	host          string
	publicHost    string
	secret        [32]byte
	protection    *http.CrossOriginProtection
	mux           *http.ServeMux
	pages         map[string]*template.Template
}

func New(db *store.Store, client *httpclient.Client, host string) (http.Handler, error) {
	if db == nil {
		return nil, store.ErrInvalid
	}
	s, err := newServer(localReader{db}, host)
	if err != nil {
		return nil, err
	}
	s.store, s.intake, s.processing, s.client = db, db, db, client
	s.sections = db
	if client != nil && client.Now != nil {
		s.now = client.Now
	}
	return s.routes()
}

// NewReadOnly serves the inspection subset. Theme changes only set a browser cookie.
func NewReadOnly(reader Reader, host string) (http.Handler, error) {
	s, err := newServer(reader, host)
	if err != nil {
		return nil, err
	}
	return s.routes()
}

func (s *Server) readOnly() bool { return s.intake == nil }

func newServer(reader Reader, host string) (*Server, error) {
	if reader == nil {
		return nil, store.ErrInvalid
	}
	addr, err := netip.ParseAddrPort(host)
	if err != nil || addr.Addr().String() != "127.0.0.1" || addr.Port() == 0 || addr.String() != host {
		return nil, errors.New("неверный локальный адрес")
	}
	s := &Server{reader: reader, now: time.Now, host: host, mux: http.NewServeMux(), protection: http.NewCrossOriginProtection()}
	if !apiOnly {
		s.pages, err = parsePages()
		if err != nil {
			return nil, err
		}
	} else if port := os.Getenv("AFTERLINK_UI_PORT"); port != "" {
		s.publicHost = "127.0.0.1:" + port
		public, err := netip.ParseAddrPort(s.publicHost)
		if err != nil || public.Port() == 0 || public.String() != s.publicHost || public == addr {
			return nil, errors.New("неверный порт интерфейса")
		}
	}
	rand.Read(s.secret[:])
	return s, nil
}

func (s *Server) routes() (http.Handler, error) {
	mux := s.mux
	mux.HandleFunc("GET /healthz", s.health)
	if !apiOnly {
		if err := s.embeddedRoutes(mux); err != nil {
			return nil, err
		}
	}
	s.catalogRoutes(mux)
	s.articlesRoutes(mux)
	s.inboxReader, _ = s.reader.(inboxReader)
	if s.inboxReader != nil {
		mux.HandleFunc("GET /inbox", s.inbox)
	}
	if s.intake != nil {
		s.intakeRoutes(mux)
	}
	if s.direct != nil || s.sections != nil {
		s.sourcesRoutes(mux)
	}
	if s.processing != nil {
		mux.HandleFunc("POST /articles/{id}/jobs", s.articleJob)
		mux.HandleFunc("POST /articles/{id}/html", s.browserHTML)
		s.processingRoutes(mux)
	}
	if d, ok := s.actions.(articleDeleter); ok && d.DeletionEnabled() {
		s.deleter = d
		mux.HandleFunc("POST /articles/{id}/delete", s.deleteArticle)
	}
	s.searchRoutes(mux)
	return s, nil
}

func (s *Server) embeddedRoutes(mux *http.ServeMux) error {
	mux.HandleFunc("POST /theme", s.theme)
	assets := map[string]string{
		"/static/ui.js":                     "text/javascript; charset=utf-8",
		"/static/assets/icons.svg":          "image/svg+xml",
		"/static/assets/chevron-down.svg":   "image/svg+xml",
		"/static/assets/Lucide-LICENSE.txt": "text/plain; charset=utf-8",
		"/static/assets/fonts/OFL.txt":      "text/plain; charset=utf-8",
		"/static/live.js":                   "text/javascript; charset=utf-8",
		"/static/range.svg":                 "image/svg+xml",
		"/favicon.ico":                      "image/x-icon",
		"/apple-touch-icon.png":             "image/png",
		"/apple-touch-icon-precomposed.png": "image/png",
	}
	for pattern, mime := range map[string]string{
		"static/*.css":                "text/css; charset=utf-8",
		"static/css/*.css":            "text/css; charset=utf-8",
		"static/assets/fonts/*.woff2": "font/woff2",
	} {
		names, err := fs.Glob(resources, pattern)
		if err != nil {
			return err
		}
		for _, name := range names {
			assets["/"+name] = mime
		}
	}
	for path, mime := range assets {
		name := strings.TrimPrefix(path, "/static")
		data, err := resources.ReadFile("static" + strings.Replace(name, "-precomposed", "", 1))
		if err != nil {
			return err
		}
		mux.HandleFunc("GET "+path, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", mime)
			_, _ = w.Write(data)
		})
	}
	return nil
}

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if err := s.reader.Health(r.Context()); err != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, `{"status":"error"}`)
		return
	}
	_, _ = io.WriteString(w, `{"status":"ok"}`)
}

func (s *Server) theme(w http.ResponseWriter, r *http.Request) {
	mode := r.PostForm.Get("theme")
	if !onlyFields(r.PostForm, "csrf", "theme", "return") || r.PostForm.Get("return") == "" || (mode != "auto" && mode != "dark" && mode != "light") {
		s.fail(w, r, store.ErrInvalid)
		return
	}
	http.SetCookie(w, &http.Cookie{Name: "theme", Value: mode, MaxAge: 31536000, Path: "/", SameSite: http.SameSiteStrictMode})
	s.redirect(w, r, back(r), "")
}
