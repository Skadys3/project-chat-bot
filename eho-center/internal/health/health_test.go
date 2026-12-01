package health

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeDB struct {
	err error
}

func (f fakeDB) PingContext(context.Context) error { return f.err }

func decode(t *testing.T, rr *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var body map[string]any
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &body))
	return body
}

// loopbackRequest имитирует Docker HEALTHCHECK и локальную отладку.
func loopbackRequest(method, target string) *http.Request {
	req := httptest.NewRequest(method, target, nil)
	req.RemoteAddr = "127.0.0.1:54321"
	return req
}

func TestHealthzReportsDatabaseAndVersion(t *testing.T) {
	handler := New("1.2.3", fakeDB{}, nil, "")

	req := loopbackRequest(http.MethodGet, "/healthz")
	rr := httptest.NewRecorder()
	handler.Healthz(rr, req)

	assert.Equal(t, http.StatusOK, rr.Code)
	assert.Contains(t, rr.Header().Get("Content-Type"), "application/json")
	assert.Equal(t, "no-store", rr.Header().Get("Cache-Control"))

	body := decode(t, rr)
	assert.Equal(t, "ok", body["status"])
	assert.Equal(t, "1.2.3", body["version"])
	assert.Equal(t, "ok", body["database"])
	_, hasReady := body["ready"]
	assert.False(t, hasReady, "healthz отвечает о живости, а не о готовности")
}

func TestHealthzHidesDetailsFromRemoteClients(t *testing.T) {
	handler := New("1.2.3", fakeDB{}, nil, "")

	// httptest по умолчанию ставит 192.0.2.1:1234 — не loopback.
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	rr := httptest.NewRecorder()
	handler.Healthz(rr, req)

	assert.Equal(t, http.StatusOK, rr.Code)
	assert.Equal(t, map[string]any{"status": "ok"}, decode(t, rr))
}

func TestHealthzHidesDetailsBehindProxyHeaders(t *testing.T) {
	handler := New("1.2.3", fakeDB{}, nil, "")

	for _, header := range proxyHeaders {
		t.Run(header, func(t *testing.T) {
			req := loopbackRequest(http.MethodGet, "/healthz")
			req.Header.Set(header, "203.0.113.10")
			rr := httptest.NewRecorder()
			handler.Healthz(rr, req)

			assert.Equal(t, http.StatusOK, rr.Code)
			assert.Equal(t, map[string]any{"status": "ok"}, decode(t, rr),
				"loopback за прокси не должен раскрывать version/database")
		})
	}
}

func TestReadyzHidesDetailsBehindProxyHeaders(t *testing.T) {
	handler := New("1.2.3", fakeDB{}, func() bool { return true }, "")

	req := loopbackRequest(http.MethodGet, "/readyz")
	req.Header.Set("X-Forwarded-For", "203.0.113.10")
	rr := httptest.NewRecorder()
	handler.Readyz(rr, req)

	assert.Equal(t, http.StatusOK, rr.Code)
	assert.Equal(t, map[string]any{"status": "ok"}, decode(t, rr))
}

func TestHealthzDetailTokenWorksBehindProxy(t *testing.T) {
	handler := New("1.2.3", fakeDB{}, nil, "secret-token")

	req := loopbackRequest(http.MethodGet, "/healthz")
	req.Header.Set("X-Forwarded-For", "203.0.113.10")
	req.Header.Set(DetailTokenHeader, "secret-token")
	rr := httptest.NewRecorder()
	handler.Healthz(rr, req)

	assert.Equal(t, http.StatusOK, rr.Code)
	body := decode(t, rr)
	assert.Equal(t, "1.2.3", body["version"])
	assert.Equal(t, "ok", body["database"])
}

func TestHealthzShowsDetailsWithDetailToken(t *testing.T) {
	handler := New("1.2.3", fakeDB{}, nil, "secret-token")

	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	req.Header.Set(DetailTokenHeader, "secret-token")
	rr := httptest.NewRecorder()
	handler.Healthz(rr, req)

	assert.Equal(t, http.StatusOK, rr.Code)
	body := decode(t, rr)
	assert.Equal(t, "1.2.3", body["version"])
	assert.Equal(t, "ok", body["database"])
}

func TestHealthzIgnoresWrongDetailToken(t *testing.T) {
	handler := New("1.2.3", fakeDB{}, nil, "secret-token")

	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	req.Header.Set(DetailTokenHeader, "wrong-token")
	rr := httptest.NewRecorder()
	handler.Healthz(rr, req)

	assert.Equal(t, http.StatusOK, rr.Code)
	assert.Equal(t, map[string]any{"status": "ok"}, decode(t, rr))
}

func TestHealthzFailsWhenDatabaseIsUnavailable(t *testing.T) {
	handler := New("dev", fakeDB{err: errors.New("database is locked")}, nil, "")

	req := loopbackRequest(http.MethodGet, "/healthz")
	rr := httptest.NewRecorder()
	handler.Healthz(rr, req)

	assert.Equal(t, http.StatusServiceUnavailable, rr.Code)
	body := decode(t, rr)
	assert.Equal(t, "unhealthy", body["status"])
	assert.Equal(t, "unavailable", body["database"])
}

func TestReadyzHonorsReadinessFlag(t *testing.T) {
	ready := false
	handler := New("dev", fakeDB{}, func() bool { return ready }, "")

	req := loopbackRequest(http.MethodGet, "/readyz")
	rr := httptest.NewRecorder()
	handler.Readyz(rr, req)
	assert.Equal(t, http.StatusServiceUnavailable, rr.Code)
	body := decode(t, rr)
	assert.Equal(t, "not_ready", body["status"])
	assert.Equal(t, false, body["ready"])

	ready = true
	rr = httptest.NewRecorder()
	handler.Readyz(rr, req)
	assert.Equal(t, http.StatusOK, rr.Code)
	body = decode(t, rr)
	assert.Equal(t, "ok", body["status"])
	assert.Equal(t, true, body["ready"])
}

func TestReadyzFailsWhenDatabaseIsUnavailable(t *testing.T) {
	handler := New("dev", fakeDB{err: errors.New("boom")}, func() bool { return true }, "")

	req := loopbackRequest(http.MethodGet, "/readyz")
	rr := httptest.NewRecorder()
	handler.Readyz(rr, req)

	assert.Equal(t, http.StatusServiceUnavailable, rr.Code)
	body := decode(t, rr)
	assert.Equal(t, "unhealthy", body["status"])
	assert.Equal(t, false, body["ready"])
}

func TestHealthRejectsUnsupportedMethods(t *testing.T) {
	handler := New("dev", fakeDB{}, nil, "")

	req := httptest.NewRequest(http.MethodPost, "/healthz", nil)
	rr := httptest.NewRecorder()
	handler.Healthz(rr, req)

	assert.Equal(t, http.StatusMethodNotAllowed, rr.Code)
	assert.Equal(t, "GET, HEAD", rr.Header().Get("Allow"))
}
