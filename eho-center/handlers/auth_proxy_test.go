//go:build cgo

package handlers

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"eho-center/internal/security"

	"github.com/stretchr/testify/assert"
)

// TestLoginAPILimiterUsesClientIPBehindTrustedProxy проверяет, что за
// доверенным proxy ключ лимитера строится по реальному клиенту, а не по
// адресу proxy, и что подделанный левый адрес X-Forwarded-For его не меняет.
func TestLoginAPILimiterUsesClientIPBehindTrustedProxy(t *testing.T) {
	initHandlersDB(t)
	security.Configure(false, []string{"192.0.2.10"})
	t.Cleanup(func() { security.Configure(false, nil) })
	resetLoginLimiter(t)

	for i := 0; i < 5; i++ {
		loginLimiter.Record("203.0.113.5|bob")
	}

	request := func(forwarded string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/login",
			strings.NewReader(`{"username":"bob","password":"secret"}`))
		req.RemoteAddr = "192.0.2.10:443"
		req.Header.Set("X-Forwarded-For", forwarded)
		rr := httptest.NewRecorder()
		LoginAPI(rr, req)
		return rr
	}

	assert.Equal(t, http.StatusTooManyRequests, request("203.0.113.5").Code,
		"исчерпанный клиент за proxy должен получать 429")
	assert.Equal(t, http.StatusTooManyRequests, request("1.1.1.1, 203.0.113.5").Code,
		"подделанный левый адрес не должен обходить лимит")

	// Другой клиент за тем же proxy использует собственный ключ: доходит до
	// проверки пароля и получает 401, а не 429.
	assert.Equal(t, http.StatusUnauthorized, request("203.0.113.6").Code,
		"разные X-Forwarded-For должны давать разные ключи лимитера")
}
