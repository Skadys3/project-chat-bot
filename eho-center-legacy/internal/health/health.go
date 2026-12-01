// Package health provides liveness and readiness handlers for the HTTP server.
package health

import (
	"context"
	"encoding/json"
	"net/http"
	"time"
)

const checkTimeout = 2 * time.Second

// Database is the subset of *database.DB used by the health checks.
type Database interface {
	PingContext(ctx context.Context) error
}

// Handler answers /healthz and /readyz.
type Handler struct {
	version string
	db      Database
	ready   func() bool
}

// New creates a health handler. ready may be nil; a nil function means the
// process is considered ready as soon as the HTTP server is accepting requests.
func New(version string, db Database, ready func() bool) *Handler {
	return &Handler{version: version, db: db, ready: ready}
}

type response struct {
	Status   string `json:"status"`
	Version  string `json:"version"`
	Database string `json:"database"`
	Ready    *bool  `json:"ready,omitempty"`
}

// Healthz reports process liveness together with a database ping.
func (h *Handler) Healthz(w http.ResponseWriter, r *http.Request) {
	h.respond(w, r, false)
}

// Readyz reports whether the service is ready to handle traffic. It includes
// the database ping and the application readiness flag.
func (h *Handler) Readyz(w http.ResponseWriter, r *http.Request) {
	h.respond(w, r, true)
}

func (h *Handler) respond(w http.ResponseWriter, r *http.Request, readiness bool) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), checkTimeout)
	defer cancel()

	body := response{
		Status:   "ok",
		Version:  h.version,
		Database: "ok",
	}
	code := http.StatusOK

	if h.db == nil || h.db.PingContext(ctx) != nil {
		body.Status = "unhealthy"
		body.Database = "unavailable"
		code = http.StatusServiceUnavailable
	}

	if readiness {
		ready := code == http.StatusOK && (h.ready == nil || h.ready())
		if !ready && code == http.StatusOK {
			body.Status = "not_ready"
			code = http.StatusServiceUnavailable
		}
		body.Ready = &ready
	}

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(body)
}
