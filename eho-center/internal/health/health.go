// Package health provides liveness and readiness handlers for the HTTP server.
package health

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"net"
	"net/http"
	"time"
)

const checkTimeout = 2 * time.Second

// DetailTokenHeader передаёт токен, разрешающий подробный ответ (версия,
// состояние БД). Без него подробности видят только запросы с loopback.
const DetailTokenHeader = "X-Health-Detail-Token"

// Database is the subset of *database.DB used by the health checks.
type Database interface {
	PingContext(ctx context.Context) error
}

// Handler answers /healthz and /readyz.
type Handler struct {
	version     string
	db          Database
	ready       func() bool
	detailToken string
}

// New создаёт health-обработчик. ready может быть nil: тогда процесс
// считается готовым сразу после старта HTTP-сервера. detailToken пустой
// означает, что подробный ответ отдаётся только запросам с loopback.
func New(version string, db Database, ready func() bool, detailToken string) *Handler {
	return &Handler{version: version, db: db, ready: ready, detailToken: detailToken}
}

type response struct {
	Status   string `json:"status"`
	Version  string `json:"version,omitempty"`
	Database string `json:"database,omitempty"`
	Ready    *bool  `json:"ready,omitempty"`
}

type statusOnly struct {
	Status string `json:"status"`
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

// proxyHeaders — признаки запроса, прошедшего через reverse proxy или
// балансировщик. Если они есть, loopback-адрес ничего не доказывает:
// прокси на том же хосте тоже выглядит как 127.0.0.1.
var proxyHeaders = []string{
	"X-Forwarded-For",
	"X-Forwarded-Host",
	"X-Real-IP",
	"Forwarded",
}

// allowsDetails: подробности получает только запрос с правильным
// X-Health-Detail-Token (пустой токен выключает условие) либо локальный
// запрос без прокси-заголовков (Docker HEALTHCHECK, отладка на хосте).
func (h *Handler) allowsDetails(r *http.Request) bool {
	if h.detailToken != "" &&
		subtle.ConstantTimeCompare([]byte(r.Header.Get(DetailTokenHeader)), []byte(h.detailToken)) == 1 {
		return true
	}
	for _, name := range proxyHeaders {
		if r.Header.Get(name) != "" {
			return false
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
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
	if !h.allowsDetails(r) {
		_ = json.NewEncoder(w).Encode(statusOnly{Status: body.Status})
		return
	}
	_ = json.NewEncoder(w).Encode(body)
}
