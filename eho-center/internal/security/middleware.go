package security

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	csrfCookie = "csrf_token"
	// maxJSONBody ограничивает тело обычных API-запросов: JSON-эндпоинты
	// не принимают больше мегабайта, а без лимита тело целиком читается
	// в память и может исчерпать её.
	maxJSONBody = 1 << 20
)

// bodyLimitExempt — маршруты потоковой загрузки файлов: у них собственные
// лимиты (maxUploadBytes), поэтому общий лимит к ним не применяется.
func bodyLimitExempt(path string) bool {
	return path == "/api/upload_file" || path == "/api/import/excel"
}

var cookieSecure bool

func Configure(secure bool) { cookieSecure = secure }

func Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; media-src 'self' blob:; connect-src 'self'; object-src 'none'; base-uri 'self'; form-action 'self'; frame-ancestors 'none'")
		w.Header().Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), payment=(), usb=()")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		if r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https" {
			w.Header().Set("Strict-Transport-Security", "max-age=31536000")
		}
		if strings.HasPrefix(r.URL.Path, "/api/") || strings.HasPrefix(r.URL.Path, "/db/") || strings.HasSuffix(r.URL.Path, ".html") || r.URL.Path == "/" || r.URL.Path == "/login" {
			w.Header().Set("Cache-Control", "no-store")
		}
		if r.Body != nil && r.Method != http.MethodGet && r.Method != http.MethodHead && !bodyLimitExempt(r.URL.Path) {
			// ContentLength меньше нуля означает chunked-тело: его длину
			// заранее не узнать, поэтому MaxBytesReader обрывает чтение.
			if r.ContentLength > maxJSONBody {
				http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
				return
			}
			r.Body = http.MaxBytesReader(w, r.Body, maxJSONBody)
		}
		if r.Method == http.MethodGet && r.URL.Path == "/api/csrf" {
			cookie, err := r.Cookie(csrfCookie)
			if err != nil || cookie.Value == "" {
				token := make([]byte, 32)
				if _, err := rand.Read(token); err != nil {
					http.Error(w, "internal server error", http.StatusInternalServerError)
					return
				}
				value := hex.EncodeToString(token)
				http.SetCookie(w, &http.Cookie{Name: csrfCookie, Value: value, Path: "/", SameSite: http.SameSiteLaxMode, Secure: cookieSecure || r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https", Expires: time.Now().Add(24 * time.Hour)})
				cookie = &http.Cookie{Value: value}
			}
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			_ = json.NewEncoder(w).Encode(map[string]string{"csrf_token": cookie.Value})
			return
		}
		if r.Method == http.MethodPost || r.Method == http.MethodPut || r.Method == http.MethodDelete {
			origin, err := url.Parse(r.Header.Get("Origin"))
			if err != nil || origin.Host == "" || !strings.EqualFold(origin.Host, r.Host) || (origin.Scheme != "http" && origin.Scheme != "https") {
				http.Error(w, "invalid origin", http.StatusForbidden)
				return
			}
			cookie, err := r.Cookie(csrfCookie)
			headerToken := r.Header.Get("X-CSRF-Token")
			if err != nil || cookie.Value == "" || headerToken == "" || subtle.ConstantTimeCompare([]byte(cookie.Value), []byte(headerToken)) != 1 {
				http.Error(w, "invalid CSRF token", http.StatusForbidden)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}
