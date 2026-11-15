package security

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCSRFEndpointIssuesTokenAndCookie(t *testing.T) {
	nextCalled := false
	handler := Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		nextCalled = true
	}))

	req := httptest.NewRequest(http.MethodGet, "/api/csrf", nil)
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)

	require.False(t, nextCalled, "эндпоинт CSRF сам отвечает на запрос")
	assert.Equal(t, http.StatusOK, rr.Code)
	assert.Contains(t, rr.Header().Get("Content-Type"), "application/json")
	assert.Equal(t, "nosniff", rr.Header().Get("X-Content-Type-Options"))
	assert.Equal(t, "DENY", rr.Header().Get("X-Frame-Options"))
	assert.NotEmpty(t, rr.Header().Get("Content-Security-Policy"))

	var body map[string]string
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &body))
	require.NotEmpty(t, body["csrf_token"])

	cookies := rr.Result().Cookies()
	require.Len(t, cookies, 1)
	assert.Equal(t, csrfCookie, cookies[0].Name)
	assert.Equal(t, body["csrf_token"], cookies[0].Value)
	assert.False(t, cookies[0].HttpOnly, "CSRF-cookie читается скриптом на странице")
}

func TestCSRFReusesExistingCookie(t *testing.T) {
	handler := Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("эндпоинт CSRF сам отвечает на запрос")
	}))

	req := httptest.NewRequest(http.MethodGet, "/api/csrf", nil)
	req.AddCookie(&http.Cookie{Name: csrfCookie, Value: "existing-token"})
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)

	var body map[string]string
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &body))
	assert.Equal(t, "existing-token", body["csrf_token"])
}

func TestCSRFProtectionForStateChangingRequests(t *testing.T) {
	tests := []struct {
		name       string
		origin     string
		host       string
		cookie     string
		header     string
		wantStatus int
		wantNext   bool
	}{
		{
			name:       "no origin",
			host:       "example.com",
			cookie:     "token",
			header:     "token",
			wantStatus: http.StatusForbidden,
		},
		{
			name:       "foreign origin",
			origin:     "https://evil.example",
			host:       "example.com",
			cookie:     "token",
			header:     "token",
			wantStatus: http.StatusForbidden,
		},
		{
			name:       "missing csrf cookie",
			origin:     "http://example.com",
			host:       "example.com",
			header:     "token",
			wantStatus: http.StatusForbidden,
		},
		{
			name:       "missing csrf header",
			origin:     "http://example.com",
			host:       "example.com",
			cookie:     "token",
			wantStatus: http.StatusForbidden,
		},
		{
			name:       "mismatched csrf token",
			origin:     "http://example.com",
			host:       "example.com",
			cookie:     "token",
			header:     "other",
			wantStatus: http.StatusForbidden,
		},
		{
			name:       "valid origin and token",
			origin:     "http://example.com",
			host:       "example.com",
			cookie:     "token",
			header:     "token",
			wantStatus: http.StatusNoContent,
			wantNext:   true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			nextCalled := false
			handler := Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				nextCalled = true
				w.WriteHeader(http.StatusNoContent)
			}))

			req := httptest.NewRequest(http.MethodPost, "/api/send-message", nil)
			req.Host = tc.host
			if tc.origin != "" {
				req.Header.Set("Origin", tc.origin)
			}
			if tc.cookie != "" {
				req.AddCookie(&http.Cookie{Name: csrfCookie, Value: tc.cookie})
			}
			if tc.header != "" {
				req.Header.Set("X-CSRF-Token", tc.header)
			}
			rr := httptest.NewRecorder()
			handler.ServeHTTP(rr, req)

			assert.Equal(t, tc.wantStatus, rr.Code)
			assert.Equal(t, tc.wantNext, nextCalled)
		})
	}
}

func TestCSRFAllowsSafeMethodsWithoutToken(t *testing.T) {
	for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodOptions} {
		t.Run(method, func(t *testing.T) {
			nextCalled := false
			handler := Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				nextCalled = true
			}))

			req := httptest.NewRequest(method, "/db/get_messages", nil)
			rr := httptest.NewRecorder()
			handler.ServeHTTP(rr, req)

			assert.True(t, nextCalled)
			assert.Equal(t, http.StatusOK, rr.Code)
		})
	}
}

func TestRequestBodyLimitRejectsDeclaredLargeBody(t *testing.T) {
	nextCalled := false
	handler := Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		nextCalled = true
	}))

	body := strings.NewReader(strings.Repeat("a", maxJSONBody+1))
	req := httptest.NewRequest(http.MethodPost, "/api/send-message", body)
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)

	assert.Equal(t, http.StatusRequestEntityTooLarge, rr.Code)
	assert.False(t, nextCalled, "слишком большое тело не должно доходить до обработчика")
}

func TestRequestBodyLimitStopsUnknownLengthBody(t *testing.T) {
	var limited bool
	handler := Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, err := io.Copy(io.Discard, r.Body)
		var maxErr *http.MaxBytesError
		limited = errors.As(err, &maxErr)
	}))

	// Обёртка скрывает конкретный тип, чтобы httptest не выставил Content-Length:
	// так проверяется chunked-тело, длину которого заранее не узнать.
	body := struct{ io.Reader }{strings.NewReader(strings.Repeat("a", maxJSONBody+1))}
	req := httptest.NewRequest(http.MethodPost, "/api/send-message", body)
	addValidCSRF(req)

	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)

	assert.True(t, limited, "чтение обязано оборваться на лимите")
}

func TestRequestBodyLimitSkipsFileUploads(t *testing.T) {
	for _, path := range []string{"/api/upload_file", "/api/import/excel"} {
		t.Run(path, func(t *testing.T) {
			nextCalled := false
			handler := Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				nextCalled = true
			}))

			req := httptest.NewRequest(http.MethodPost, path, strings.NewReader("data"))
			req.ContentLength = maxJSONBody * 2
			addValidCSRF(req)

			rr := httptest.NewRecorder()
			handler.ServeHTTP(rr, req)

			assert.True(t, nextCalled, "загрузка файлов имеет собственный лимит")
			assert.Equal(t, http.StatusOK, rr.Code)
		})
	}
}

func addValidCSRF(req *http.Request) {
	req.Host = "example.com"
	req.Header.Set("Origin", "http://example.com")
	req.Header.Set("X-CSRF-Token", "token")
	req.AddCookie(&http.Cookie{Name: csrfCookie, Value: "token"})
}
func TestSecurityHeadersAndHSTS(t *testing.T) {
	handler := Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)

	csp := rr.Header().Get("Content-Security-Policy")
	for _, directive := range []string{"frame-ancestors 'none'", "object-src 'none'", "base-uri 'self'", "form-action 'self'", "connect-src 'self'"} {
		assert.Contains(t, csp, directive)
	}
	assert.NotEmpty(t, rr.Header().Get("Permissions-Policy"))
	assert.Empty(t, rr.Header().Get("Strict-Transport-Security"), "по HTTP HSTS не отдаём")

	req = httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("X-Forwarded-Proto", "https")
	rr = httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	assert.Contains(t, rr.Header().Get("Strict-Transport-Security"), "max-age=")
}
