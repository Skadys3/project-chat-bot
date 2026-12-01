package handlers

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"

	"eho-center-legacy/auth"
	"eho-center-legacy/ratelimit"
	"eho-center-legacy/util"
)

var loginLimiter = ratelimit.New(15 * time.Minute)

// LoginPage отдаёт HTML-страницу логина.
// func LoginPage(w http.ResponseWriter, r *http.Request) {
// 	w.Header().Set("Content-Type", "text/html; charset=utf-8")
// 	w.Write(loginHTML)
// }

// LoginAPI принимает JSON {username, password}, ставит cookie.
func LoginAPI(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		slog.Warn("rejected malformed login request", "error", err)
		util.WriteJSON(w, map[string]any{"error": "Некорректный JSON"}, http.StatusBadRequest)
		return
	}
	clientIP, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		clientIP = r.RemoteAddr
	}
	if !loginLimiter.Allow(strings.ToLower(clientIP)+"|"+strings.ToLower(strings.TrimSpace(body.Username)), 5) {
		w.Header().Set("Retry-After", "900")
		util.WriteJSON(w, map[string]any{"success": false, "error": "Слишком много попыток входа", "code": "TOO_MANY_ATTEMPTS"}, http.StatusTooManyRequests)
		return
	}

	if err := auth.Login(w, r, body.Username, body.Password); err != nil {
		if errors.Is(err, auth.ErrInvalidCredentials) {
			util.WriteJSON(w, map[string]any{
				"error": "Неверный логин или пароль",
				"code":  "INVALID_CREDENTIALS",
			}, http.StatusUnauthorized)
			return
		}
		slog.Error("login failed", "error", err)
		util.WriteJSON(w, map[string]any{"success": false, "error": "Ошибка входа"}, http.StatusInternalServerError)
		return
	}

	user, err := auth.UserByUsername(body.Username)
	if err != nil {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Не удалось получить состояние сессии"}, http.StatusInternalServerError)
		return
	}
	util.WriteJSON(w, map[string]any{"success": true, "must_change_password": user.MustChangePassword}, http.StatusOK)
}

func (h *Handler) ChangePasswordAPI(w http.ResponseWriter, r *http.Request) {
	user, ok := auth.UserFromContext(r.Context())
	if !ok {
		util.WriteJSON(w, map[string]any{
			"error": "не авторизован",
			"code":  "UNAUTHORIZED",
		}, http.StatusUnauthorized)
		return
	}

	// Лимит: 5 попыток за 15 минут на пользователя.
	key := fmt.Sprintf("pwd:%d", user.ID)
	if !h.PasswordLimiter.Allow(key, 5) {
		w.Header().Set("Retry-After", "900")
		util.WriteJSON(w, map[string]any{
			"error": "Слишком много попыток. Попробуйте через 15 минут.",
			"code":  "TOO_MANY_ATTEMPTS",
		}, http.StatusTooManyRequests)
		return
	}

	var body struct {
		OldPassword string `json:"old_password"`
		NewPassword string `json:"new_password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		slog.Warn("malformed password change request", "error", err)
		util.WriteJSON(w, map[string]any{
			"error": "Некорректный JSON",
		}, http.StatusBadRequest)
		return
	}

	// Проверки входа — до вызова auth.ChangePassword, чтобы дать понятный код ошибки.
	if len(body.NewPassword) < 8 {
		util.WriteJSON(w, map[string]any{
			"error": "Новый пароль должен быть не короче 8 символов",
			"code":  "WEAK_PASSWORD",
		}, http.StatusBadRequest)
		return
	}
	if body.OldPassword == body.NewPassword {
		util.WriteJSON(w, map[string]any{
			"error": "Новый пароль совпадает со старым",
			"code":  "SAME_PASSWORD",
		}, http.StatusBadRequest)
		return
	}

	var currentToken string
	if c, err := r.Cookie("session_token"); err == nil {
		currentToken = c.Value
	}

	err := auth.ChangePassword(user.ID, body.OldPassword, body.NewPassword, currentToken)
	switch {
	case errors.Is(err, auth.ErrInvalidCredentials):
		// Старый пароль неверный — отдаём 401 и НЕ раскрываем, был ли
		// пользователь найден. Это важно против перебора user_id.
		util.WriteJSON(w, map[string]any{
			"error": "Неверный текущий пароль",
			"code":  "INVALID_OLD_PASSWORD",
		}, http.StatusUnauthorized)
		return
	case err != nil:
		slog.Error("password change failed", "error", err)
		util.WriteJSON(w, map[string]any{"success": false, "error": "Ошибка смены пароля"}, http.StatusInternalServerError)
		return
	}

	util.WriteJSON(w, map[string]any{"success": true}, http.StatusOK)
}

// LogoutAPI удаляет сессию.
func LogoutAPI(w http.ResponseWriter, r *http.Request) {
	if err := auth.Logout(w, r); err != nil {
		slog.Error("logout failed", "error", err)
		util.WriteJSON(w, map[string]any{"success": false, "error": "Ошибка выхода"}, http.StatusInternalServerError)
		return
	}
	util.WriteJSON(w, map[string]any{"success": true}, http.StatusOK)
}
