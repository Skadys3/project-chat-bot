package security

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"net"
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

var (
	cookieSecure   bool
	trustedProxies proxySet
	allowedOrigins []string
)

// proxySet — разобранный список доверенных reverse proxy: отдельные IP и
// подсети.
type proxySet struct {
	ips  []net.IP
	nets []*net.IPNet
}

// Configure задаёт режим cookie, адреса reverse proxy, которым доверяем
// заголовки X-Forwarded-*, и необязательный список разрешённых Origin.
// Пустой список прокси означает, что заголовкам не верим ни от кого.
func Configure(secure bool, proxies []string, origins ...[]string) {
	cookieSecure = secure
	trustedProxies = parseProxies(proxies)
	allowedOrigins = nil
	if len(origins) > 0 {
		allowedOrigins = normalizeOrigins(origins[0])
	}
}

// normalizeOrigins приводит настроенные источники к виду scheme://host.
func normalizeOrigins(values []string) []string {
	normalized := make([]string, 0, len(values))
	for _, raw := range values {
		u, err := url.Parse(strings.TrimSpace(raw))
		if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
			continue
		}
		normalized = append(normalized, strings.ToLower(u.Scheme+"://"+u.Host))
	}
	return normalized
}

func parseProxies(values []string) proxySet {
	var set proxySet
	for _, raw := range values {
		entry := strings.TrimSpace(raw)
		if entry == "" {
			continue
		}
		if strings.Contains(entry, "/") {
			if _, network, err := net.ParseCIDR(entry); err == nil {
				set.nets = append(set.nets, network)
			}
			continue
		}
		if ip := net.ParseIP(entry); ip != nil {
			set.ips = append(set.ips, ip)
		}
	}
	return set
}

func (s proxySet) contains(ip net.IP) bool {
	if ip == nil {
		return false
	}
	for _, candidate := range s.ips {
		if candidate.Equal(ip) {
			return true
		}
	}
	for _, network := range s.nets {
		if network.Contains(ip) {
			return true
		}
	}
	return false
}

func remoteIP(r *http.Request) net.IP {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	return net.ParseIP(strings.Trim(host, "[]"))
}

// parseForwardedIP разбирает адрес из X-Forwarded-For: допускаются IPv4,
// IPv6 и варианты с портом.
func parseForwardedIP(raw string) net.IP {
	value := strings.TrimSpace(raw)
	if value == "" {
		return nil
	}
	if host, _, err := net.SplitHostPort(value); err == nil {
		value = host
	}
	return net.ParseIP(strings.Trim(value, "[]"))
}

// ClientIP возвращает IP клиента с учётом доверенных reverse proxy.
// Заголовку X-Forwarded-For верим только когда непосредственный peer входит
// в TRUSTED_PROXIES. Цепочку смотрим справа налево и берём первый адрес, не
// входящий в доверенные: крайний левый адрес контролирует сам клиент.
func ClientIP(r *http.Request) string {
	peer := remoteIP(r)
	peerText := r.RemoteAddr
	if peer != nil {
		peerText = peer.String()
	}
	if !trustedProxies.contains(peer) {
		return peerText
	}

	values := r.Header.Values("X-Forwarded-For")
	if len(values) == 0 {
		return peerText
	}
	entries := strings.Split(strings.Join(values, ","), ",")
	for i := len(entries) - 1; i >= 0; i-- {
		entry := strings.TrimSpace(entries[i])
		if entry == "" {
			continue
		}
		ip := parseForwardedIP(entry)
		if ip == nil {
			// Некорректный элемент цепочки не даёт оснований доверять
			// адресам левее него.
			return peerText
		}
		if !trustedProxies.contains(ip) {
			return ip.String()
		}
	}
	return peerText
}

// IsHTTPS сообщает, что запрос пришёл по HTTPS: напрямую, либо через
// доверенный reverse proxy с X-Forwarded-Proto: https. Заголовку от
// недоверенного адреса не верим.
func IsHTTPS(r *http.Request) bool {
	if cookieSecure || r.TLS != nil {
		return true
	}
	if !strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https") {
		return false
	}
	return trustedProxies.contains(remoteIP(r))
}

// originAllowed проверяет Origin запроса. Кроме прямого совпадения с Host
// допускаются X-Forwarded-Host от доверенного proxy и явный список
// ALLOWED_ORIGINS.
func originAllowed(origin *url.URL, r *http.Request) bool {
	if origin == nil || origin.Host == "" || (origin.Scheme != "http" && origin.Scheme != "https") ||
		(origin.Path != "" && origin.Path != "/") || origin.RawQuery != "" || origin.Fragment != "" || origin.User != nil {
		return false
	}
	if strings.EqualFold(origin.Host, r.Host) {
		return true
	}
	if trustedProxies.contains(remoteIP(r)) {
		forwarded := strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-Host"), ",")[0])
		if forwarded != "" && strings.EqualFold(origin.Host, forwarded) {
			return true
		}
	}
	normalized := strings.ToLower(origin.Scheme + "://" + origin.Host)
	for _, allowed := range allowedOrigins {
		if normalized == allowed {
			return true
		}
	}
	return false
}

// writeForbidden отдаёт JSON с машинным кодом, чтобы фронтенд мог
// отличить истёкший CSRF-токен от чужого Origin.
func writeForbidden(w http.ResponseWriter, message, code string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusForbidden)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": message, "code": code})
}

func Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; media-src 'self' blob:; connect-src 'self'; object-src 'none'; base-uri 'self'; form-action 'self'; frame-ancestors 'none'")
		w.Header().Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), payment=(), usb=()")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Cross-Origin-Opener-Policy", "same-origin")
		w.Header().Set("Referrer-Policy", "no-referrer")
		if IsHTTPS(r) {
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
		if r.URL.Path == "/api/csrf" && r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
			return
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
				http.SetCookie(w, &http.Cookie{Name: csrfCookie, Value: value, Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: IsHTTPS(r), Expires: time.Now().Add(24 * time.Hour)})
				cookie = &http.Cookie{Value: value}
			}
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			_ = json.NewEncoder(w).Encode(map[string]string{"csrf_token": cookie.Value})
			return
		}
		if r.Method == http.MethodPost || r.Method == http.MethodPut || r.Method == http.MethodDelete {
			origin, err := url.Parse(r.Header.Get("Origin"))
			if err != nil || !originAllowed(origin, r) {
				writeForbidden(w, "Недопустимый источник запроса", "origin_invalid")
				return
			}
			cookie, err := r.Cookie(csrfCookie)
			headerToken := r.Header.Get("X-CSRF-Token")
			if err != nil || cookie.Value == "" || headerToken == "" || subtle.ConstantTimeCompare([]byte(cookie.Value), []byte(headerToken)) != 1 {
				writeForbidden(w, "Недействительный CSRF-токен", "csrf_invalid")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}
