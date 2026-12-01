package auth

import (
	"context"
	"encoding/json"
	"net/http"
)

// RequireAuth — обёртка для хендлеров, требующих авторизации.
// Если сессии нет — отдаёт 401 JSON (для API) или редирект (для страниц).
func RequireAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		user, err := UserFromRequest(r)
		if err != nil {
			// Если это API-запрос, отвечаем JSON.
			// Если запрос из браузера за HTML — редиректим на /login.
			if wantsHTML(r) {
				http.Redirect(w, r, "/login", http.StatusFound)
				return
			}
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusUnauthorized)
			w.Write([]byte(`{"error":"требуется авторизация"}`))
			return
		}

		// Кладём пользователя в контекст, чтобы хендлер мог его достать.
		if user.MustChangePassword {
			if r.URL.Path == "/" && r.Method == http.MethodGet {
				if r.URL.Query().Get("must_change_password") != "1" {
					http.Redirect(w, r, "/?must_change_password=1", http.StatusSeeOther)
					return
				}
			} else if r.URL.Path != "/api/change-password" && r.URL.Path != "/api/logout" {
				w.Header().Set("Content-Type", "application/json; charset=utf-8")
				w.WriteHeader(http.StatusForbidden)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"success":              false,
					"error":                "Сначала смените временный пароль",
					"code":                 "PASSWORD_CHANGE_REQUIRED",
					"must_change_password": true,
				})
				return
			}
		}

		ctx := context.WithValue(r.Context(), userContextKey, user)
		next(w, r.WithContext(ctx))
	}
}

// UserFromContext достаёт пользователя, положенного RequireAuth.
func UserFromContext(ctx context.Context) (*User, bool) {
	u, ok := ctx.Value(userContextKey).(*User)
	return u, ok
}

// wantsHTML — эвристика: браузер шлёт Accept: text/html.
func wantsHTML(r *http.Request) bool {
	return r.Header.Get("Accept") != "" &&
		contains(r.Header.Get("Accept"), "text/html")
}

func contains(s, sub string) bool {
	return len(s) >= len(sub) && (s == sub || indexOf(s, sub) >= 0)
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}
