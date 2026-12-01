package auth

import (
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"time"

	"golang.org/x/crypto/bcrypt"

	database "eho-center-legacy/database_module"
)

const (
	// Имя cookie, где лежит токен сессии.
	sessionCookie = "session_token"
	// Время жизни сессии.
	sessionTTLDefault = 7 * 24 * time.Hour
)

var (
	sessionTTL   = sessionTTLDefault
	cookieSecure bool
)

var (
	ErrInvalidCredentials = errors.New("auth: неверный логин или пароль")
	ErrNoSession          = errors.New("auth: сессия не найдена")
	ErrSessionExpired     = errors.New("auth: сессия истекла")
)

// User — данные пользователя для контекста.
type User struct {
	ID                 int64
	Username           string
	MustChangePassword bool
}

func ConfigureSession(ttl time.Duration, secure bool) {
	if ttl > 0 {
		sessionTTL = ttl
	}
	cookieSecure = secure
}

// contextKey — приватный тип для ключей в context.Context.
type contextKey struct{ name string }

var userContextKey = contextKey{"auth.user"}

// CreateUser создаёт нового пользователя с хешем пароля.
func CreateUser(username, password string) error {
	return CreateUserWithMustChange(username, password, false)
}

func CreateUserWithMustChange(username, password string, mustChange bool) error {
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return fmt.Errorf("auth: bcrypt: %w", err)
	}

	db := database.GetDB()
	_, err = db.Exec(
		`INSERT INTO users(username, password_hash, must_change_password) VALUES (?, ?, ?)`,
		username, string(hash), mustChange,
	)
	if err != nil {
		return fmt.Errorf("auth: create user: %w", err)
	}
	return nil
}

// Login проверяет логин/пароль, создаёт сессию, ставит cookie.
func Login(w http.ResponseWriter, r *http.Request, username, password string) error {
	db := database.GetDB()

	var (
		id   int64
		hash string
	)
	err := db.QueryRow(
		`SELECT id, password_hash FROM users WHERE username = ?`,
		username,
	).Scan(&id, &hash)

	if errors.Is(err, sql.ErrNoRows) {
		return ErrInvalidCredentials
	}
	if err != nil {
		return fmt.Errorf("auth: query user: %w", err)
	}

	if err := bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)); err != nil {
		return ErrInvalidCredentials
	}

	// Если у клиента уже была сессия — удалим её.
	if old, err := r.Cookie(sessionCookie); err == nil {
		_, _ = database.GetDB().Exec(
			`DELETE FROM sessions WHERE token = ?`, old.Value,
		)
	}

	token, err := newToken()
	if err != nil {
		return fmt.Errorf("auth: generate token: %w", err)
	}

	expiresAt := time.Now().Add(sessionTTL)
	_, err = db.Exec(
		`INSERT INTO sessions(token, user_id, expires_at) VALUES (?, ?, ?)`,
		token, id, expiresAt.UTC().Format(time.RFC3339),
	)
	if err != nil {
		return fmt.Errorf("auth: insert session: %w", err)
	}

	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookie,
		Value:    token,
		Path:     "/",
		HttpOnly: true, // JS не должен читать токен
		Secure:   cookieSecure || r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https",
		SameSite: http.SameSiteLaxMode, // защита от CSRF
		Expires:  expiresAt,
		MaxAge:   int(sessionTTL.Seconds()),
	})
	return nil
}

// ChangePassword меняет пароль пользователя.
// Требует верный старый пароль — это защита от смены пароля с украденной сессией.
func ChangePassword(userID int64, oldPassword, newPassword string, currentToken string) error {
	if oldPassword == "" || newPassword == "" {
		return fmt.Errorf("auth: пустой пароль")
	}
	if oldPassword == newPassword {
		return fmt.Errorf("auth: новый пароль совпадает со старым")
	}
	if len(newPassword) < 8 {
		return fmt.Errorf("auth: новый пароль короче 8 символов")
	}

	db := database.GetDB()

	// 1. Достаём текущий хеш.
	var currentHash string
	err := db.QueryRow(
		`SELECT password_hash FROM users WHERE id = ?`, userID,
	).Scan(&currentHash)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("auth: пользователь не найден")
	}
	if err != nil {
		return fmt.Errorf("auth: query user: %w", err)
	}

	// 2. Сверяем старый пароль с хешем.
	if err := bcrypt.CompareHashAndPassword(
		[]byte(currentHash), []byte(oldPassword),
	); err != nil {
		return ErrInvalidCredentials
	}

	// 3. Считаем хеш нового пароля.
	newHash, err := bcrypt.GenerateFromPassword(
		[]byte(newPassword), bcrypt.DefaultCost,
	)
	if err != nil {
		return fmt.Errorf("auth: bcrypt: %w", err)
	}

	// Update the password and invalidate all other sessions atomically.
	tx, err := db.Begin()
	if err != nil {
		return fmt.Errorf("auth: begin: %w", err)
	}
	defer tx.Rollback()

	if _, err := tx.Exec(
		`UPDATE users SET password_hash = ?, must_change_password = 0 WHERE id = ?`,
		string(newHash), userID,
	); err != nil {
		return fmt.Errorf("auth: update password: %w", err)
	}

	if _, err := tx.Exec(
		`DELETE FROM sessions WHERE user_id = ? AND token != ?`,
		userID, currentToken,
	); err != nil {
		return fmt.Errorf("auth: delete sessions: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("auth: commit: %w", err)
	}

	return nil
}

func ValidateCSRF(cookieToken, headerToken string) bool {
	return cookieToken != "" && headerToken != "" && subtle.ConstantTimeCompare([]byte(cookieToken), []byte(headerToken)) == 1
}

func StartSessionCleanup() {
	go func() {
		ticker := time.NewTicker(time.Hour)
		defer ticker.Stop()
		for range ticker.C {
			_, _ = database.GetDB().Exec(`DELETE FROM sessions WHERE expires_at <= ?`, time.Now().UTC().Format(time.RFC3339))
		}
	}()
}

// Logout удаляет сессию и сбрасывает cookie.
func Logout(w http.ResponseWriter, r *http.Request) error {
	c, err := r.Cookie(sessionCookie)
	if err == nil {
		_, _ = database.GetDB().Exec(
			`DELETE FROM sessions WHERE token = ?`, c.Value,
		)
	}

	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookie,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		MaxAge:   -1,
		Secure:   cookieSecure || r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https",
		SameSite: http.SameSiteLaxMode,
	})
	return nil
}

// UserFromRequest достаёт пользователя по cookie-сессии.
// Возвращает ErrNoSession, если cookie нет или сессия невалидна.
func UserFromRequest(r *http.Request) (*User, error) {
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		return nil, ErrNoSession
	}

	db := database.GetDB()
	var (
		u         User
		expiresAt string
	)
	err = db.QueryRow(`
		SELECT u.id, u.username, u.must_change_password, s.expires_at
		FROM sessions s
		JOIN users u ON u.id = s.user_id
		WHERE s.token = ?
	`, c.Value).Scan(&u.ID, &u.Username, &u.MustChangePassword, &expiresAt)

	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNoSession
	}
	if err != nil {
		return nil, fmt.Errorf("auth: query session: %w", err)
	}

	exp, err := time.Parse(time.RFC3339, expiresAt)
	if err != nil || time.Now().After(exp) {
		// чистим просроченную сессию
		_, _ = db.Exec(`DELETE FROM sessions WHERE token = ?`, c.Value)
		return nil, ErrSessionExpired
	}

	return &u, nil
}

func UserByUsername(username string) (*User, error) {
	var user User
	err := database.GetDB().QueryRow(`SELECT id, username, must_change_password FROM users WHERE username = ?`, username).Scan(&user.ID, &user.Username, &user.MustChangePassword)
	if err != nil {
		return nil, fmt.Errorf("auth: load user after login: %w", err)
	}
	return &user, nil
}

// newToken — 32 байта случайности в hex.
func newToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}
