package handlers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"eho-center-legacy/ratelimit"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func resetLoginLimiter(t *testing.T) {
	t.Helper()
	original := loginLimiter
	loginLimiter = ratelimit.New(15 * time.Minute)
	t.Cleanup(func() {
		loginLimiter.Stop()
		loginLimiter = original
	})
}

func TestLoginAPIReturns429WhenRateLimited(t *testing.T) {
	resetLoginLimiter(t)

	for i := 0; i < 5; i++ {
		require.True(t, loginLimiter.Allow("203.0.113.9|bob", 5))
	}

	req := httptest.NewRequest(http.MethodPost, "/api/login",
		strings.NewReader(`{"username":"bob","password":"secret"}`))
	req.RemoteAddr = "203.0.113.9:54321"
	rr := httptest.NewRecorder()

	LoginAPI(rr, req)

	assert.Equal(t, http.StatusTooManyRequests, rr.Code)
	assert.Equal(t, "900", rr.Header().Get("Retry-After"))

	var body map[string]any
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &body))
	assert.Equal(t, false, body["success"])
	assert.Equal(t, "TOO_MANY_ATTEMPTS", body["code"])
}

func TestLoginAPIRejectsMalformedJSON(t *testing.T) {
	resetLoginLimiter(t)

	req := httptest.NewRequest(http.MethodPost, "/api/login", strings.NewReader("{"))
	req.RemoteAddr = "203.0.113.10:54321"
	rr := httptest.NewRecorder()

	LoginAPI(rr, req)

	assert.Equal(t, http.StatusBadRequest, rr.Code)
	assert.Contains(t, rr.Body.String(), "Некорректный JSON")
}
