package security

import (
	"crypto/tls"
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
	assert.Equal(t, "same-origin", rr.Header().Get("Cross-Origin-Opener-Policy"))
	csp := rr.Header().Get("Content-Security-Policy")
	assert.NotEmpty(t, csp)
	assert.NotContains(t, csp, "unsafe-inline", "стили должны подключаться только из файлов")
	assert.Contains(t, csp, "style-src 'self'")

	var body map[string]string
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &body))
	require.NotEmpty(t, body["csrf_token"])

	cookies := rr.Result().Cookies()
	require.Len(t, cookies, 1)
	assert.Equal(t, csrfCookie, cookies[0].Name)
	assert.Equal(t, body["csrf_token"], cookies[0].Value)
	assert.True(t, cookies[0].HttpOnly, "CSRF-cookie не читается скриптом: токен приходит из /api/csrf")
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
	Configure(false, nil)
	t.Cleanup(func() { Configure(false, nil) })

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

func TestCSRFRejectionReturnsJSONCode(t *testing.T) {
	Configure(false, nil)
	t.Cleanup(func() { Configure(false, nil) })

	handler := Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("next handler must not run")
	}))

	tests := []struct {
		name   string
		mutate func(*http.Request)
		code   string
	}{
		{
			name: "foreign origin",
			mutate: func(r *http.Request) {
				r.Header.Set("Origin", "https://evil.example")
			},
			code: "origin_invalid",
		},
		{
			name: "origin with path",
			mutate: func(r *http.Request) {
				r.Header.Set("Origin", "http://example.com/unexpected")
			},
			code: "origin_invalid",
		},
		{
			name: "missing csrf cookie",
			mutate: func(r *http.Request) {
				r.Header.Set("Origin", "http://example.com")
				r.Header.Set("X-CSRF-Token", "token")
			},
			code: "csrf_invalid",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/api/send-message", nil)
			req.Host = "example.com"
			tc.mutate(req)
			rr := httptest.NewRecorder()
			handler.ServeHTTP(rr, req)

			require.Equal(t, http.StatusForbidden, rr.Code)
			assert.Contains(t, rr.Header().Get("Content-Type"), "application/json")
			var body map[string]string
			require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &body))
			assert.Equal(t, tc.code, body["code"])
			assert.NotEmpty(t, body["error"])
		})
	}
}

func TestOriginAllowsForwardedHostFromTrustedProxy(t *testing.T) {
	Configure(false, []string{"192.0.2.10"})
	t.Cleanup(func() { Configure(false, nil) })

	nextCalled := false
	handler := Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		nextCalled = true
		w.WriteHeader(http.StatusNoContent)
	}))

	req := httptest.NewRequest(http.MethodPost, "/api/send-message", nil)
	req.RemoteAddr = "192.0.2.10:4321"
	req.Host = "internal:3000"
	req.Header.Set("Origin", "https://public.example")
	req.Header.Set("X-Forwarded-Host", "public.example")
	req.Header.Set("X-CSRF-Token", "token")
	req.AddCookie(&http.Cookie{Name: csrfCookie, Value: "token"})
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)

	assert.Equal(t, http.StatusNoContent, rr.Code)
	assert.True(t, nextCalled)
}

func TestOriginForwardedHostIgnoredFromUntrustedPeer(t *testing.T) {
	Configure(false, []string{"192.0.2.10"})
	t.Cleanup(func() { Configure(false, nil) })

	handler := Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("next handler must not run")
	}))

	req := httptest.NewRequest(http.MethodPost, "/api/send-message", nil)
	req.RemoteAddr = "203.0.113.5:4321"
	req.Host = "internal:3000"
	req.Header.Set("Origin", "https://public.example")
	req.Header.Set("X-Forwarded-Host", "public.example")
	req.Header.Set("X-CSRF-Token", "token")
	req.AddCookie(&http.Cookie{Name: csrfCookie, Value: "token"})
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)

	assert.Equal(t, http.StatusForbidden, rr.Code)
}

func TestOriginAllowsConfiguredOrigin(t *testing.T) {
	Configure(false, nil, []string{"https://app.example"})
	t.Cleanup(func() { Configure(false, nil) })

	nextCalled := false
	handler := Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		nextCalled = true
		w.WriteHeader(http.StatusNoContent)
	}))

	req := httptest.NewRequest(http.MethodPost, "/api/send-message", nil)
	req.Host = "internal:3000"
	req.Header.Set("Origin", "https://app.example")
	req.Header.Set("X-CSRF-Token", "token")
	req.AddCookie(&http.Cookie{Name: csrfCookie, Value: "token"})
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)

	assert.Equal(t, http.StatusNoContent, rr.Code)
	assert.True(t, nextCalled)
}

func TestCSRFEndpointRejectsNonGET(t *testing.T) {
	handler := Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("next handler must not run")
	}))

	req := httptest.NewRequest(http.MethodPost, "/api/csrf", nil)
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)

	assert.Equal(t, http.StatusMethodNotAllowed, rr.Code)
	assert.Equal(t, http.MethodGet, rr.Header().Get("Allow"))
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

func clientIPRequest(remoteAddr string, forwarded ...string) *http.Request {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = remoteAddr
	for _, value := range forwarded {
		req.Header.Add("X-Forwarded-For", value)
	}
	return req
}

func TestClientIPIgnoresHeaderWithoutTrustedProxy(t *testing.T) {
	Configure(false, nil)
	t.Cleanup(func() { Configure(false, nil) })

	req := clientIPRequest("198.51.100.10:4321", "203.0.113.5")
	assert.Equal(t, "198.51.100.10", ClientIP(req))

	// Заголовок не должен влиять на ключ лимитера, даже если подставлен
	// вручную.
	req.Header.Set("X-Forwarded-For", "1.2.3.4")
	assert.Equal(t, "198.51.100.10", ClientIP(req))
}

func TestClientIPDifferentForwardedAddressesGiveDifferentKeys(t *testing.T) {
	Configure(false, []string{"192.0.2.0/24"})
	t.Cleanup(func() { Configure(false, nil) })

	first := ClientIP(clientIPRequest("192.0.2.10:1000", "203.0.113.5"))
	second := ClientIP(clientIPRequest("192.0.2.10:1000", "203.0.113.6"))

	assert.Equal(t, "203.0.113.5", first)
	assert.Equal(t, "203.0.113.6", second)
	assert.NotEqual(t, first, second, "разные клиенты за proxy не должны делить ключ")
}

func TestClientIPUsesRightmostUntrustedAddress(t *testing.T) {
	Configure(false, []string{"192.0.2.10", "198.51.100.7"})
	t.Cleanup(func() { Configure(false, nil) })

	// Левый адрес подделан клиентом, прокси дописал реальный справа.
	req := clientIPRequest("192.0.2.10:1000", "1.1.1.1, 203.0.113.5, 198.51.100.7")
	assert.Equal(t, "203.0.113.5", ClientIP(req),
		"подделанный левый адрес не должен становиться ключом лимитера")
}

func TestClientIPHandlesIPv6AndPorts(t *testing.T) {
	Configure(false, []string{"2001:db8::2", "192.0.2.10"})
	t.Cleanup(func() { Configure(false, nil) })

	tests := []struct {
		name       string
		remoteAddr string
		forwarded  string
		want       string
	}{
		{"ipv6 peer no header", "[2001:db8::2]:1234", "", "2001:db8::2"},
		{"ipv6 forwarded", "[2001:db8::2]:1234", "2001:db8::5", "2001:db8::5"},
		{"ipv6 forwarded with brackets and port", "[2001:db8::2]:1234", "[2001:db8::5]:443", "2001:db8::5"},
		{"ipv4 forwarded with port", "192.0.2.10:1234", "203.0.113.5:443", "203.0.113.5"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := clientIPRequest(tc.remoteAddr, tc.forwarded)
			assert.Equal(t, tc.want, ClientIP(req))
		})
	}
}

func TestClientIPFallsBackOnMalformedChain(t *testing.T) {
	Configure(false, []string{"192.0.2.10"})
	t.Cleanup(func() { Configure(false, nil) })

	req := clientIPRequest("192.0.2.10:1000", "203.0.113.5, not-an-ip")
	assert.Equal(t, "192.0.2.10", ClientIP(req))
}

func TestSecurityHeadersAndHSTS(t *testing.T) {
	Configure(false, nil)
	t.Cleanup(func() { Configure(false, nil) })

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
	assert.Equal(t, "same-origin", rr.Header().Get("Cross-Origin-Opener-Policy"))
	assert.NotEmpty(t, rr.Header().Get("Permissions-Policy"))
	assert.Empty(t, rr.Header().Get("Strict-Transport-Security"), "по HTTP HSTS не отдаём")

	req = httptest.NewRequest(http.MethodGet, "/", nil)
	req.TLS = &tls.ConnectionState{}
	rr = httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	assert.Contains(t, rr.Header().Get("Strict-Transport-Security"), "max-age=")

	req = httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "198.51.100.10:1234"
	req.Header.Set("X-Forwarded-Proto", "https")
	rr = httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	assert.Empty(t, rr.Header().Get("Strict-Transport-Security"), "заголовку недоверенного proxy не верим")

	Configure(false, []string{"192.0.2.0/24"})
	req = httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("X-Forwarded-Proto", "https")
	rr = httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	assert.Contains(t, rr.Header().Get("Strict-Transport-Security"), "max-age=", "доверенному proxy верим")
}

func TestCSRFCookieSecureOnlyFromTrustedProxy(t *testing.T) {
	Configure(false, nil)
	t.Cleanup(func() { Configure(false, nil) })

	handler := Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("эндпоинт CSRF сам отвечает на запрос")
	}))

	req := httptest.NewRequest(http.MethodGet, "/api/csrf", nil)
	req.RemoteAddr = "198.51.100.10:1234"
	req.Header.Set("X-Forwarded-Proto", "https")
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)

	cookies := rr.Result().Cookies()
	require.Len(t, cookies, 1)
	assert.False(t, cookies[0].Secure, "недоверенный X-Forwarded-Proto не включает Secure")
	assert.True(t, cookies[0].HttpOnly)

	Configure(false, []string{"198.51.100.10"})
	rr = httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	cookies = rr.Result().Cookies()
	require.Len(t, cookies, 1)
	assert.True(t, cookies[0].Secure, "за доверенным proxy cookie должна быть Secure")
}
