package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"time"
	"unicode/utf8"

	"golang.org/x/crypto/bcrypt"

	database "eho-center/database_module"
	"eho-center/internal/security"
)

const (
	// SessionCookieName — имя cookie, где лежит исходный токен сессии.
	// В таблице sessions хранится только SHA-256 от него.
	SessionCookieName = "session_token"
	sessionCookie     = SessionCookieName

	// Время жизни сессии.
	sessionTTLDefault = 7 * 24 * time.Hour

	// maxSessionsPerUser ограничивает число одновременных сессий: при
	// входе самые старые удаляются, чтобы украденный токен не жил вечно.
	maxSessionsPerUser = 10

	// Минимальная и рекомендуемая длина пароля в символах (рунах), а также
	// предельный размер в байтах: bcrypt игнорирует всё после 72 байт.
	MinPasswordRunes         = 8
	RecommendedPasswordRunes = 12
	MaxPasswordBytes         = 72
)

var (
	ErrPasswordTooShort = fmt.Errorf("пароль должен быть не короче %d символов (рекомендуется %d)", MinPasswordRunes, RecommendedPasswordRunes)
	ErrPasswordTooLong  = fmt.Errorf("пароль не должен быть длиннее %d байт", MaxPasswordBytes)
)

// HashToken возвращает SHA-256 hex от токена сессии. В БД хранится только
// хеш: утечка таблицы sessions не даёт готовых cookie.
func HashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// ValidatePassword проверяет длину пароля в символах и байтах.
func ValidatePassword(password string) error {
	if utf8.RuneCountInString(password) < MinPasswordRunes {
		return ErrPasswordTooShort
	}
	if len(password) > MaxPasswordBytes {
		return ErrPasswordTooLong
	}
	return nil
}

var (
	sessionTTL   = sessionTTLDefault
	cookieSecure bool
)

var (
	ErrInvalidCredentials = errors.New("auth: неверный логин или пароль")
	ErrNoSession          = errors.New("auth: сессия не найдена")
	ErrSessionExpired     = errors.New("auth: сессия истекла")
)

// compareHashAndPassword отделён в переменную, чтобы тест мог детерминированно
// проверить вызов bcrypt для несуществующего логина без измерения времени.
var compareHashAndPassword = bcrypt.CompareHashAndPassword

// dummyPasswordHash — заведомо валидный bcrypt-хеш. Его проверка занимает
// столько же времени, сколько проверка пароля реального пользователя,
// поэтому по задержке ответа нельзя определить, существует ли логин.
var dummyPasswordHash = func() []byte {
	hash, err := bcrypt.GenerateFromPassword([]byte("dummy-password-for-timing"), bcrypt.DefaultCost)
	if err != nil {
		return nil
	}
	return hash
}()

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
		// Выполняем bcrypt вхолостую, чтобы время ответа не выдавало
		// отсутствие пользователя.
		if len(dummyPasswordHash) > 0 {
			_ = compareHashAndPassword(dummyPasswordHash, []byte(password))
		}
		return ErrInvalidCredentials
	}
	if err != nil {
		return fmt.Errorf("auth: query user: %w", err)
	}

	if err := compareHashAndPassword([]byte(hash), []byte(password)); err != nil {
		return ErrInvalidCredentials
	}

	token, err := newToken()
	if err != nil {
		return fmt.Errorf("auth: generate token: %w", err)
	}
	expiresAt := time.Now().Add(sessionTTL)

	tx, err := db.Begin()
	if err != nil {
		return fmt.Errorf("auth: begin session transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	// Если у клиента уже была сессия — удалим её.
	if old, err := r.Cookie(sessionCookie); err == nil {
		if _, err := tx.Exec(
			`DELETE FROM sessions WHERE token = ?`, HashToken(old.Value),
		); err != nil {
			return fmt.Errorf("auth: delete previous session: %w", err)
		}
	}

	if _, err := tx.Exec(
		`INSERT INTO sessions(token, user_id, expires_at) VALUES (?, ?, ?)`,
		HashToken(token), id, expiresAt.UTC().Format(time.RFC3339),
	); err != nil {
		return fmt.Errorf("auth: insert session: %w", err)
	}

	// Оставляем только самые свежие сессии пользователя. rowid нужен,
	// потому что created_at хранится с точностью до секунды.
	if _, err := tx.Exec(
		`DELETE FROM sessions
		 WHERE user_id = ? AND rowid NOT IN (
			SELECT rowid FROM sessions WHERE user_id = ?
			ORDER BY created_at DESC, rowid DESC LIMIT ?
		 )`, id, id, maxSessionsPerUser); err != nil {
		return fmt.Errorf("auth: prune old sessions: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("auth: commit session: %w", err)
	}

	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookie,
		Value:    token,
		Path:     "/",
		HttpOnly: true, // JS не должен читать токен
		Secure:   cookieSecure || security.IsHTTPS(r),
		SameSite: http.SameSiteLaxMode, // защита от CSRF
		Expires:  expiresAt,
		MaxAge:   int(sessionTTL.Seconds()),
	})
	return nil
}

func ValidateCSRF(cookieToken, headerToken string) bool {
	return cookieToken != "" && headerToken != "" && subtle.ConstantTimeCompare([]byte(cookieToken), []byte(headerToken)) == 1
}

// StartSessionCleanup запускает фоновую очистку просроченных сессий.
// Останавливается вместе с ctx.
func StartSessionCleanup(ctx context.Context) {
	go sessionCleanupLoop(ctx, time.Hour)
}

func sessionCleanupLoop(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		return
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			_, _ = database.GetDB().Exec(`DELETE FROM sessions WHERE expires_at <= ?`, time.Now().UTC().Format(time.RFC3339))
		}
	}
}

// Logout удаляет сессию и сбрасывает cookie.
func Logout(w http.ResponseWriter, r *http.Request) error {
	c, err := r.Cookie(sessionCookie)
	if err == nil {
		_, _ = database.GetDB().Exec(
			`DELETE FROM sessions WHERE token = ?`, HashToken(c.Value),
		)
	}

	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookie,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		MaxAge:   -1,
		Secure:   cookieSecure || security.IsHTTPS(r),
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
	`, HashToken(c.Value)).Scan(&u.ID, &u.Username, &u.MustChangePassword, &expiresAt)

	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNoSession
	}
	if err != nil {
		return nil, fmt.Errorf("auth: query session: %w", err)
	}

	exp, err := time.Parse(time.RFC3339, expiresAt)
	if err != nil || time.Now().After(exp) {
		// чистим просроченную сессию
		_, _ = db.Exec(`DELETE FROM sessions WHERE token = ?`, HashToken(c.Value))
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
