//go:build cgo

package auth

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	database "eho-center/database_module"
	"eho-center/internal/security"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"
)

func initAuthDB(t *testing.T) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "auth-test.db")
	require.NoError(t, database.Init(database.Config{Path: path, Password: "test-db-password"}))
	t.Cleanup(func() {
		if db := database.GetDB(); db != nil {
			_ = db.Close()
		}
	})
	ConfigureSession(time.Hour, false)
	t.Cleanup(func() { ConfigureSession(sessionTTLDefault, false) })
}

func loginRequest(username, password string) *http.Request {
	req := httptest.NewRequest(http.MethodPost, "/api/login", nil)
	req.RemoteAddr = "203.0.113.10:4321"
	return req
}

func TestLoginCreatesSession(t *testing.T) {
	initAuthDB(t)
	require.NoError(t, CreateUser("alice", "correct-password"))

	rr := httptest.NewRecorder()
	req := loginRequest("alice", "correct-password")
	require.NoError(t, Login(rr, req, "alice", "correct-password"))

	var sessionCookieValue string
	for _, cookie := range rr.Result().Cookies() {
		if cookie.Name == sessionCookie {
			sessionCookieValue = cookie.Value
			assert.True(t, cookie.HttpOnly)
		}
	}
	require.NotEmpty(t, sessionCookieValue)

	var sessionCount int
	require.NoError(t, database.GetDB().QueryRow(`SELECT COUNT(*) FROM sessions`).Scan(&sessionCount))
	assert.Equal(t, 1, sessionCount)

	authed := httptest.NewRequest(http.MethodGet, "/", nil)
	authed.AddCookie(&http.Cookie{Name: sessionCookie, Value: sessionCookieValue})
	user, err := UserFromRequest(authed)
	require.NoError(t, err)
	assert.Equal(t, "alice", user.Username)
	assert.False(t, user.MustChangePassword)
}

func TestLoginRejectsInvalidCredentials(t *testing.T) {
	initAuthDB(t)
	require.NoError(t, CreateUser("alice", "correct-password"))

	tests := []struct {
		name     string
		username string
		password string
	}{
		{name: "wrong password", username: "alice", password: "wrong-password"},
		{name: "unknown user", username: "nobody", password: "correct-password"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rr := httptest.NewRecorder()
			err := Login(rr, loginRequest(tc.username, tc.password), tc.username, tc.password)
			assert.ErrorIs(t, err, ErrInvalidCredentials)
			assert.Empty(t, rr.Result().Cookies())

			var sessionCount int
			require.NoError(t, database.GetDB().QueryRow(`SELECT COUNT(*) FROM sessions`).Scan(&sessionCount))
			assert.Equal(t, 0, sessionCount)
		})
	}
}

func TestLoginRotatesExistingSession(t *testing.T) {
	initAuthDB(t)
	require.NoError(t, CreateUser("alice", "correct-password"))

	first := httptest.NewRecorder()
	require.NoError(t, Login(first, loginRequest("alice", "correct-password"), "alice", "correct-password"))
	firstToken := first.Result().Cookies()[0].Value

	second := httptest.NewRecorder()
	req := loginRequest("alice", "correct-password")
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: firstToken})
	require.NoError(t, Login(second, req, "alice", "correct-password"))
	secondToken := second.Result().Cookies()[0].Value

	require.NotEqual(t, firstToken, secondToken)

	var sessionCount int
	require.NoError(t, database.GetDB().QueryRow(`SELECT COUNT(*) FROM sessions`).Scan(&sessionCount))
	assert.Equal(t, 1, sessionCount)

	oldSession := httptest.NewRequest(http.MethodGet, "/", nil)
	oldSession.AddCookie(&http.Cookie{Name: sessionCookie, Value: firstToken})
	_, err := UserFromRequest(oldSession)
	assert.ErrorIs(t, err, ErrNoSession)
}

func TestUserFromRequestHandlesMissingAndUnknownSessions(t *testing.T) {
	initAuthDB(t)

	_, err := UserFromRequest(httptest.NewRequest(http.MethodGet, "/", nil))
	assert.ErrorIs(t, err, ErrNoSession)

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: "does-not-exist"})
	_, err = UserFromRequest(req)
	assert.ErrorIs(t, err, ErrNoSession)
}

func TestUserFromRequestRejectsExpiredSession(t *testing.T) {
	initAuthDB(t)
	require.NoError(t, CreateUser("alice", "correct-password"))

	var userID int64
	require.NoError(t, database.GetDB().QueryRow(`SELECT id FROM users WHERE username = ?`, "alice").Scan(&userID))
	_, err := database.GetDB().Exec(
		`INSERT INTO sessions(token, user_id, expires_at) VALUES(?, ?, ?)`,
		HashToken("expired-token"), userID, time.Now().Add(-time.Hour).UTC().Format(time.RFC3339))
	require.NoError(t, err)

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: "expired-token"})
	_, err = UserFromRequest(req)
	assert.ErrorIs(t, err, ErrSessionExpired)

	var sessionCount int
	require.NoError(t, database.GetDB().QueryRow(`SELECT COUNT(*) FROM sessions WHERE token = ?`, HashToken("expired-token")).Scan(&sessionCount))
	assert.Equal(t, 0, sessionCount, "просроченная сессия должна удаляться")
}

func TestUpdateUserPasswordResetsOtherSessions(t *testing.T) {
	initAuthDB(t)
	require.NoError(t, CreateUser("alice", "old-password"))

	var userID int64
	require.NoError(t, database.GetDB().QueryRow(`SELECT id FROM users WHERE username = ?`, "alice").Scan(&userID))
	for _, token := range []string{"current-token", "other-token"} {
		_, err := database.GetDB().Exec(
			`INSERT INTO sessions(token, user_id, expires_at) VALUES(?, ?, ?)`,
			HashToken(token), userID, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
		require.NoError(t, err)
	}

	newHash, err := bcrypt.GenerateFromPassword([]byte("new-password"), bcrypt.DefaultCost)
	require.NoError(t, err)
	require.NoError(t, database.UpdateUserPassword(userID, string(newHash), HashToken("current-token")))

	var currentCount, otherCount int
	require.NoError(t, database.GetDB().QueryRow(`SELECT COUNT(*) FROM sessions WHERE token = ?`, HashToken("current-token")).Scan(&currentCount))
	require.NoError(t, database.GetDB().QueryRow(`SELECT COUNT(*) FROM sessions WHERE token = ?`, HashToken("other-token")).Scan(&otherCount))
	assert.Equal(t, 1, currentCount, "текущая сессия должна сохраниться")
	assert.Equal(t, 0, otherCount, "остальные сессии должны быть сброшены")

	var storedHash string
	var mustChange int
	require.NoError(t, database.GetDB().QueryRow(`SELECT password_hash, must_change_password FROM users WHERE id = ?`, userID).Scan(&storedHash, &mustChange))
	assert.NoError(t, bcrypt.CompareHashAndPassword([]byte(storedHash), []byte("new-password")))
	assert.Equal(t, 0, mustChange)

	rr := httptest.NewRecorder()
	require.NoError(t, Login(rr, loginRequest("alice", "new-password"), "alice", "new-password"))
	assert.NotEmpty(t, rr.Result().Cookies())
}

func TestLogoutDeletesSession(t *testing.T) {
	initAuthDB(t)
	require.NoError(t, CreateUser("alice", "correct-password"))

	login := httptest.NewRecorder()
	require.NoError(t, Login(login, loginRequest("alice", "correct-password"), "alice", "correct-password"))
	token := login.Result().Cookies()[0].Value

	req := httptest.NewRequest(http.MethodPost, "/api/logout", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: token})
	rr := httptest.NewRecorder()
	require.NoError(t, Logout(rr, req))

	var sessionCount int
	require.NoError(t, database.GetDB().QueryRow(`SELECT COUNT(*) FROM sessions WHERE token = ?`, HashToken(token)).Scan(&sessionCount))
	assert.Equal(t, 0, sessionCount)

	cookies := rr.Result().Cookies()
	require.Len(t, cookies, 1)
	assert.Equal(t, sessionCookie, cookies[0].Name)
	assert.Equal(t, -1, cookies[0].MaxAge)
}

func TestLoginStoresHashedSessionToken(t *testing.T) {
	initAuthDB(t)
	require.NoError(t, CreateUser("alice", "correct-password"))

	rr := httptest.NewRecorder()
	require.NoError(t, Login(rr, loginRequest("alice", "correct-password"), "alice", "correct-password"))
	token := rr.Result().Cookies()[0].Value

	var stored string
	require.NoError(t, database.GetDB().QueryRow(`SELECT token FROM sessions`).Scan(&stored))
	assert.Equal(t, HashToken(token), stored)
	assert.NotEqual(t, token, stored, "в БД не должен лежать исходный cookie-токен")
}

func TestLoginLimitsSessionsPerUser(t *testing.T) {
	initAuthDB(t)
	require.NoError(t, CreateUser("alice", "correct-password"))

	var userID int64
	require.NoError(t, database.GetDB().QueryRow(`SELECT id FROM users WHERE username = 'alice'`).Scan(&userID))
	for i := 0; i < maxSessionsPerUser; i++ {
		_, err := database.GetDB().Exec(
			`INSERT INTO sessions(token, user_id, expires_at) VALUES(?, ?, ?)`,
			HashToken(fmt.Sprintf("old-token-%d", i)), userID,
			time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
		require.NoError(t, err)
	}

	rr := httptest.NewRecorder()
	require.NoError(t, Login(rr, loginRequest("alice", "correct-password"), "alice", "correct-password"))

	var count int
	require.NoError(t, database.GetDB().QueryRow(`SELECT COUNT(*) FROM sessions WHERE user_id = ?`, userID).Scan(&count))
	assert.Equal(t, maxSessionsPerUser, count)

	var oldest, newest int
	require.NoError(t, database.GetDB().QueryRow(`SELECT COUNT(*) FROM sessions WHERE token = ?`, HashToken("old-token-0")).Scan(&oldest))
	require.NoError(t, database.GetDB().QueryRow(`SELECT COUNT(*) FROM sessions WHERE token = ?`, HashToken(fmt.Sprintf("old-token-%d", maxSessionsPerUser-1))).Scan(&newest))
	assert.Equal(t, 0, oldest, "самая старая сессия должна быть удалена")
	assert.Equal(t, 1, newest, "свежие сессии должны остаться")
}

func TestSessionCleanupStopsWithContext(t *testing.T) {
	initAuthDB(t)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		sessionCleanupLoop(ctx, time.Hour)
		close(done)
	}()

	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("sessionCleanupLoop не остановился по отмене контекста")
	}
}

func TestResetUserPasswordDeletesAllSessions(t *testing.T) {
	initAuthDB(t)
	require.NoError(t, CreateUser("alice", "old-password"))

	var userID int64
	require.NoError(t, database.GetDB().QueryRow(`SELECT id FROM users WHERE username = 'alice'`).Scan(&userID))
	for _, token := range []string{"first-token", "second-token"} {
		_, err := database.GetDB().Exec(
			`INSERT INTO sessions(token, user_id, expires_at) VALUES(?, ?, ?)`,
			HashToken(token), userID, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
		require.NoError(t, err)
	}

	newHash, err := bcrypt.GenerateFromPassword([]byte("new-password"), bcrypt.DefaultCost)
	require.NoError(t, err)
	require.NoError(t, database.ResetUserPassword(userID, string(newHash)))

	var count int
	require.NoError(t, database.GetDB().QueryRow(`SELECT COUNT(*) FROM sessions WHERE user_id = ?`, userID).Scan(&count))
	assert.Equal(t, 0, count, "сброс пароля должен завершить все сессии")

	var mustChange int
	require.NoError(t, database.GetDB().QueryRow(`SELECT must_change_password FROM users WHERE id = ?`, userID).Scan(&mustChange))
	assert.Equal(t, 1, mustChange)
}

func TestRequireAuthWithMustChangePassword(t *testing.T) {
	initAuthDB(t)
	require.NoError(t, CreateUserWithMustChange("bob", "temporary-password", true))

	login := httptest.NewRecorder()
	require.NoError(t, Login(login, loginRequest("bob", "temporary-password"), "bob", "temporary-password"))
	token := login.Result().Cookies()[0].Value

	blocked := httptest.NewRecorder()
	nextCalled := false
	handler := RequireAuth(func(w http.ResponseWriter, r *http.Request) { nextCalled = true })
	req := httptest.NewRequest(http.MethodPost, "/api/send-message", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: token})
	handler(blocked, req)

	assert.False(t, nextCalled)
	assert.Equal(t, http.StatusForbidden, blocked.Code)
	var body map[string]any
	require.NoError(t, json.Unmarshal(blocked.Body.Bytes(), &body))
	assert.Equal(t, "PASSWORD_CHANGE_REQUIRED", body["code"])

	changePage := httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: token})
	handler(changePage, req)
	assert.Equal(t, http.StatusSeeOther, changePage.Code)
	assert.Equal(t, "/?must_change_password=1", changePage.Header().Get("Location"))

	for _, path := range []string{"/api/change-password", "/api/logout"} {
		nextCalled = false
		allowed := httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodPost, path, nil)
		req.AddCookie(&http.Cookie{Name: sessionCookie, Value: token})
		handler(allowed, req)
		assert.True(t, nextCalled, path)
		assert.Equal(t, http.StatusOK, allowed.Code)
	}
}
func TestLoginUnknownUserPerformsPasswordHash(t *testing.T) {
	initAuthDB(t)
	require.NotEmpty(t, dummyPasswordHash, "хеш-заглушка должен быть валидным bcrypt")

	start := time.Now()
	rr := httptest.NewRecorder()
	err := Login(rr, loginRequest("nobody", "wrong-password"), "nobody", "wrong-password")
	require.ErrorIs(t, err, ErrInvalidCredentials)

	assert.GreaterOrEqual(t, time.Since(start), 5*time.Millisecond,
		"проверка несуществующего логина должна занимать время bcrypt")
}

func TestLoginUnknownUserRunsBcrypt(t *testing.T) {
	initAuthDB(t)
	require.NoError(t, CreateUser("known", "correct-password"))

	calls := 0
	previous := compareHashAndPassword
	compareHashAndPassword = func(hash, password []byte) error {
		calls++
		assert.Equal(t, dummyPasswordHash, hash, "для несуществующего логина нужен dummy-хеш")
		assert.Equal(t, []byte("wrong-password"), password)
		return previous(hash, password)
	}
	t.Cleanup(func() { compareHashAndPassword = previous })

	err := Login(httptest.NewRecorder(), loginRequest("nobody", "wrong-password"), "nobody", "wrong-password")
	require.ErrorIs(t, err, ErrInvalidCredentials)
	assert.Equal(t, 1, calls, "bcrypt должен вызываться и для несуществующего логина")
}

func TestLoginCookieSecureBehindTrustedProxy(t *testing.T) {
	initAuthDB(t)
	require.NoError(t, CreateUser("alice", "correct-password"))

	security.Configure(false, []string{"203.0.113.10"})
	t.Cleanup(func() { security.Configure(false, nil) })

	req := loginRequest("alice", "correct-password")
	req.Header.Set("X-Forwarded-Proto", "https")

	rr := httptest.NewRecorder()
	require.NoError(t, Login(rr, req, "alice", "correct-password"))

	cookies := rr.Result().Cookies()
	require.Len(t, cookies, 1)
	assert.True(t, cookies[0].Secure, "за доверенным proxy cookie должна быть Secure")
	assert.True(t, cookies[0].HttpOnly)
}
