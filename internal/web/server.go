package web

import (
	"crypto/rand"
	"embed"
	"errors"
	"html/template"
	"io"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"github.com/jtprogru/afterlink/internal/httpclient"
	"github.com/jtprogru/afterlink/internal/store"
)

//go:embed templates/*.html static/*
var resources embed.FS

type Server struct {
	store      *store.Store
	client     *httpclient.Client
	now        func() time.Time
	host       string
	secret     [32]byte
	protection *http.CrossOriginProtection
	mux        *http.ServeMux
	pages      map[string]*template.Template
}

func New(db *store.Store, client *httpclient.Client, host string) (http.Handler, error) {
	addr, err := netip.ParseAddrPort(host)
	if err != nil || addr.Addr().String() != "127.0.0.1" || addr.Port() == 0 || addr.String() != host {
		return nil, errors.New("неверный локальный адрес")
	}
	pages, err := parsePages()
	if err != nil {
		return nil, err
	}
	mux := http.NewServeMux()
	s := &Server{store: db, client: client, now: time.Now, host: host, mux: mux, protection: http.NewCrossOriginProtection(), pages: pages}
	if client != nil && client.Now != nil {
		s.now = client.Now
	}
	rand.Read(s.secret[:])
	mux.HandleFunc("GET /healthz", s.health)
	mux.HandleFunc("POST "+articlesAPIPath, s.addArticlesAPI)
	mux.HandleFunc("POST /theme", s.theme)
	for path, mime := range map[string]string{
		"/static/style.css":                 "text/css; charset=utf-8",
		"/static/live.js":                   "text/javascript; charset=utf-8",
		"/static/range.svg":                 "image/svg+xml",
		"/favicon.ico":                      "image/x-icon",
		"/apple-touch-icon.png":             "image/png",
		"/apple-touch-icon-precomposed.png": "image/png",
	} {
		name := strings.TrimPrefix(path, "/static")
		data, err := resources.ReadFile("static" + strings.Replace(name, "-precomposed", "", 1))
		if err != nil {
			return nil, err
		}
		mux.HandleFunc("GET "+path, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", mime)
			_, _ = w.Write(data)
		})
	}
	s.catalogRoutes(mux)
	s.articlesRoutes(mux)
	s.processingRoutes(mux)
	s.sourcesRoutes(mux)
	s.searchRoutes(mux)
	return s, nil
}

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if err := s.store.Health(r.Context()); err != nil {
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
