package handlers

import (
	"encoding/json"
	"errors"
	"net/http"

	"EHO_Center/auth"
	"EHO_Center/util"
)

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
		util.WriteJSON(w, map[string]any{
			"error":   "Некорректный JSON",
			"details": err.Error(),
		}, http.StatusBadRequest)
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
		util.WriteJSON(w, map[string]any{
			"error":   "Ошибка входа",
			"details": err.Error(),
		}, http.StatusInternalServerError)
		return
	}

	user, err := auth.UserFromRequest(r)
	if err != nil {
		util.WriteJSON(w, map[string]any{"success": false, "error": "Не удалось получить состояние сессии"}, http.StatusInternalServerError)
		return
	}
	util.WriteJSON(w, map[string]any{"success": true, "must_change_password": user.MustChangePassword}, http.StatusOK)
}

// LogoutAPI удаляет сессию.
func LogoutAPI(w http.ResponseWriter, r *http.Request) {
	if err := auth.Logout(w, r); err != nil {
		util.WriteJSON(w, map[string]any{"error": err.Error()}, http.StatusInternalServerError)
		return
	}
	util.WriteJSON(w, map[string]any{"success": true}, http.StatusOK)
}
