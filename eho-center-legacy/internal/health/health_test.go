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

func TestHealthzReportsDatabaseAndVersion(t *testing.T) {
	handler := New("1.2.3", fakeDB{}, nil)

	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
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

func TestHealthzFailsWhenDatabaseIsUnavailable(t *testing.T) {
	handler := New("dev", fakeDB{err: errors.New("database is locked")}, nil)

	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	rr := httptest.NewRecorder()
	handler.Healthz(rr, req)

	assert.Equal(t, http.StatusServiceUnavailable, rr.Code)
	body := decode(t, rr)
	assert.Equal(t, "unhealthy", body["status"])
	assert.Equal(t, "unavailable", body["database"])
}

func TestReadyzHonorsReadinessFlag(t *testing.T) {
	ready := false
	handler := New("dev", fakeDB{}, func() bool { return ready })

	req := httptest.NewRequest(http.MethodGet, "/readyz", nil)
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
	handler := New("dev", fakeDB{err: errors.New("boom")}, func() bool { return true })

	req := httptest.NewRequest(http.MethodGet, "/readyz", nil)
	rr := httptest.NewRecorder()
	handler.Readyz(rr, req)

	assert.Equal(t, http.StatusServiceUnavailable, rr.Code)
	body := decode(t, rr)
	assert.Equal(t, "unhealthy", body["status"])
	assert.Equal(t, false, body["ready"])
}

func TestHealthRejectsUnsupportedMethods(t *testing.T) {
	handler := New("dev", fakeDB{}, nil)

	req := httptest.NewRequest(http.MethodPost, "/healthz", nil)
	rr := httptest.NewRecorder()
	handler.Healthz(rr, req)

	assert.Equal(t, http.StatusMethodNotAllowed, rr.Code)
	assert.Equal(t, "GET, HEAD", rr.Header().Get("Allow"))
}
