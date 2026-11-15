package handlers

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"

	"eho-center/auth"
	database "eho-center/database_module"
	"eho-center/internal/config"
	"eho-center/ratelimit"
	"eho-center/util"

	"golang.org/x/crypto/bcrypt"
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

// LogoutAPI удаляет сессию.
func LogoutAPI(w http.ResponseWriter, r *http.Request) {
	if err := auth.Logout(w, r); err != nil {
		slog.Error("logout failed", "error", err)
		util.WriteJSON(w, map[string]any{"error": "Ошибка выхода"}, http.StatusInternalServerError)
		return
	}
	util.WriteJSON(w, map[string]any{"success": true}, http.StatusOK)
}

// ChangePassword — обработчик смены пароля.
func ChangePassword(w http.ResponseWriter, r *http.Request) {
	user, ok := auth.UserFromContext(r.Context())
	if !ok {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Не авторизован"}, http.StatusUnauthorized)
		return
	}

	var reqBody struct {
		OldPassword string `json:"old_password"`
		NewPassword string `json:"new_password"`
	}

	if err := json.NewDecoder(r.Body).Decode(&reqBody); err != nil {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Ошибка чтения данных"}, http.StatusBadRequest)
		return
	}

	if reqBody.OldPassword == "" || reqBody.NewPassword == "" {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Заполните все поля"}, http.StatusBadRequest)
		return
	}
	if len(reqBody.NewPassword) < 8 {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Новый пароль должен быть не короче 8 символов"}, http.StatusBadRequest)
		return
	}
	if reqBody.OldPassword == reqBody.NewPassword {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Новый пароль должен отличаться от текущего"}, http.StatusBadRequest)
		return
	}

	db := database.GetDB()
	var currentHash string
	if err := db.QueryRow(`SELECT password_hash FROM users WHERE id = ?`, user.ID).Scan(&currentHash); err != nil {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Ошибка базы данных"}, http.StatusInternalServerError)
		return
	}
	if err := bcrypt.CompareHashAndPassword([]byte(currentHash), []byte(reqBody.OldPassword)); err != nil {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Неверный текущий пароль"}, http.StatusBadRequest)
		return
	}

	newHash, err := bcrypt.GenerateFromPassword([]byte(reqBody.NewPassword), bcrypt.DefaultCost)
	if err != nil {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Ошибка шифрования"}, http.StatusInternalServerError)
		return
	}

	currentToken := ""
	if cookie, err := r.Cookie("session_token"); err == nil {
		currentToken = cookie.Value
	}
	if err := database.UpdateUserPassword(user.ID, string(newHash), currentToken); err != nil {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Ошибка сохранения в БД"}, http.StatusInternalServerError)
		return
	}

	// Пароль сменён — временный пароль из bootstrap-файла больше не нужен.
	if err := config.RemoveBootstrapPassword(); err != nil {
		slog.Warn("failed to remove bootstrap password file", "error", err)
	}

	util.WriteJSON(w, map[string]any{"success": true, "message": "Пароль успешно изменен"}, http.StatusOK)
}
