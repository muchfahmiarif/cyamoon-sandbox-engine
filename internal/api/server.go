// Package api exposes the HTTP control plane: templates, sandboxes, exports,
// and the token-gated download redirect.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"sync/atomic"
	"time"

	"sandbox-engine/internal/config"
	"sandbox-engine/internal/db"
	"sandbox-engine/internal/engine"
	"sandbox-engine/internal/export"
	"sandbox-engine/internal/storage"
)

type Server struct {
	cfg   *config.Config
	store *db.Store
	eng   *engine.Engine
	pub   *engine.Publisher
	exp   *export.Exporter
	st    *storage.Storage

	// In-memory template listing. Every templates-table write (publish status
	// flips, merch sync, create) marks it dirty via the store's change hook,
	// so a steady-state listing costs zero SQLite reads — the request path
	// only pays one atomic load for the dirty flag.
	tplSnap  atomic.Pointer[[]db.Template]
	tplDirty atomic.Bool
}

func New(cfg *config.Config, store *db.Store, eng *engine.Engine, pub *engine.Publisher,
	exp *export.Exporter, st *storage.Storage) *Server {
	s := &Server{cfg: cfg, store: store, eng: eng, pub: pub, exp: exp, st: st}
	s.tplDirty.Store(true)
	store.SetTemplatesChangedHook(func() { s.tplDirty.Store(true) })
	return s
}

func (s *Server) Routes() http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	// The token in the path IS the auth for downloads.
	mux.HandleFunc("GET /d/{token}", s.handleDownload)

	mux.HandleFunc("GET /api/v1/templates", s.auth(s.handleListTemplates))
	mux.HandleFunc("POST /api/v1/templates", s.auth(s.admin(s.handleCreateTemplate)))
	mux.HandleFunc("POST /api/v1/templates/{slug}/publish", s.auth(s.admin(s.handlePublishTemplate)))
	mux.HandleFunc("POST /api/v1/users", s.auth(s.admin(s.handleCreateUser)))
	mux.HandleFunc("GET /api/v1/me", s.auth(s.handleMe))

	mux.HandleFunc("GET /api/v1/sandboxes", s.auth(s.handleListSandboxes))
	mux.HandleFunc("POST /api/v1/sandboxes", s.auth(s.handleCreateSandbox))
	mux.HandleFunc("GET /api/v1/sandboxes/{id}", s.auth(s.handleGetSandbox))
	mux.HandleFunc("DELETE /api/v1/sandboxes/{id}", s.auth(s.handleDestroySandbox))
	mux.HandleFunc("POST /api/v1/sandboxes/{id}/export", s.auth(s.handleExportSandbox))

	return s.withLogging(mux)
}

// ---------------------------------------------------------------------------
// middleware

type ctxKey int

const userKey ctxKey = 1

func userFrom(ctx context.Context) *db.User {
	u, _ := ctx.Value(userKey).(*db.User)
	return u
}

func (s *Server) auth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		const prefix = "Bearer "
		authz := r.Header.Get("Authorization")
		if len(authz) <= len(prefix) || authz[:len(prefix)] != prefix {
			writeErr(w, http.StatusUnauthorized, "missing bearer token")
			return
		}
		user, err := s.store.GetUserByTokenHash(db.HashToken(authz[len(prefix):]))
		if err != nil {
			writeErr(w, http.StatusUnauthorized, "invalid token")
			return
		}
		next(w, r.WithContext(context.WithValue(r.Context(), userKey, user)))
	}
}

func (s *Server) admin(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		u := userFrom(r.Context())
		if u == nil || !u.IsAdmin {
			writeErr(w, http.StatusForbidden, "admin token required")
			return
		}
		next(w, r)
	}
}

func (s *Server) withLogging(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		next.ServeHTTP(w, r)
		log.Printf("%s %s (%s)", r.Method, r.URL.Path, time.Since(start).Round(time.Millisecond))
	})
}

// ---------------------------------------------------------------------------
// json helpers

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func decodeJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid body: "+err.Error())
		return false
	}
	return true
}

func pathValue(r *http.Request, name string) string {
	return r.PathValue(name)
}

// presign returns a short-lived S4 GET URL for the download redirect.
func (s *Server) presign(ctx context.Context, key string) (string, error) {
	if s.st == nil {
		return "", errors.New("s4 storage not configured")
	}
	return s.st.PresignedGet(ctx, key, s.cfg.ExportPresignTTL)
}
