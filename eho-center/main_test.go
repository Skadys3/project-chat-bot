package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"eho-center/auth"
	database "eho-center/database_module"
	"eho-center/internal/config"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestConfigureHTTPTransportDoesNotReplaceDefault(t *testing.T) {
	before := http.DefaultTransport

	transport, err := configureHTTPTransport()
	require.NoError(t, err)
	require.NotNil(t, transport)

	assert.True(t, before == http.DefaultTransport, "глобальный http.DefaultTransport не должен меняться")
	assert.True(t, before != transport, "для MAX нужен отдельный клон транспорта")
	require.NotNil(t, transport.TLSClientConfig)
	assert.NotNil(t, transport.TLSClientConfig.RootCAs, "корневые сертификаты должны быть заданы явно")
}

func TestCheckUnexpectedArgs(t *testing.T) {
	assert.NoError(t, checkUnexpectedArgs(nil))
	assert.NoError(t, checkUnexpectedArgs([]string{}))

	err := checkUnexpectedArgs([]string{"/app/eho-center", "-reset-admin-password"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "неожиданные аргументы")
	assert.Contains(t, err.Error(), "/app/eho-center")
	assert.Contains(t, err.Error(), "путь к бинарнику")
}

// TestFlagSetStopsAtBinaryPath воспроизводит лишний путь к бинарнику:
// `docker run IMAGE /app/eho-center -reset-admin-password` передаёт его
// позиционным аргументом, flag останавливается и сброс не срабатывает.
func TestFlagSetStopsAtBinaryPath(t *testing.T) {
	fs := flag.NewFlagSet("eho-center", flag.ContinueOnError)
	reset := fs.Bool("reset-admin-password", false, "")
	require.NoError(t, fs.Parse([]string{"/app/eho-center", "-reset-admin-password"}))
	assert.False(t, *reset, "флаг после позиционного аргумента не разбирается")
	require.Error(t, checkUnexpectedArgs(fs.Args()))
}

func TestVacuumAndVerifyBackup(t *testing.T) {
	_, cfg := initResetTestDB(t)
	require.NoError(t, auth.CreateUserWithMustChange("admin", "old-admin-password", false))
	// CLI-режим стартует без открытой БД: закрываем соединение, иначе
	// повторный Init потеряет старый дескриптор.
	require.NoError(t, database.GetDB().Close())

	dest := filepath.Join(t.TempDir(), "backup.db")
	stale := dest + ".partial"
	require.NoError(t, os.WriteFile(stale, []byte("stale"), 0600))

	var vacuumOut bytes.Buffer
	require.NoError(t, vacuumDatabase(cfg, dest, &vacuumOut))
	assert.Equal(t, dest+"\n", vacuumOut.String())
	assert.NoFileExists(t, stale, "временный .partial должен быть переименован")

	info, err := os.Stat(dest)
	require.NoError(t, err)
	if runtime.GOOS != "windows" {
		assert.Equal(t, os.FileMode(0600), info.Mode().Perm(), "бэкап должен быть недоступен другим")
	}

	var verifyOut bytes.Buffer
	require.NoError(t, verifyBackupFile(cfg, dest, &verifyOut))
	assert.Contains(t, verifyOut.String(), "verified: "+dest)

	err = verifyBackupFile(config.Config{DBPath: cfg.DBPath, DBPassword: "wrong-password"}, dest, &bytes.Buffer{})
	require.Error(t, err, "чужой DB_PASSWORD не должен проходить проверку бэкапа")
}

func TestVacuumCleansPartialWhenPublishFails(t *testing.T) {
	_, cfg := initResetTestDB(t)
	require.NoError(t, database.GetDB().Close())

	dir := t.TempDir()
	dest := filepath.Join(dir, "backup.db")
	require.NoError(t, os.Mkdir(dest, 0700))

	err := vacuumDatabase(cfg, dest, &bytes.Buffer{})
	require.Error(t, err)
	assert.NoFileExists(t, dest+".partial", "неудачная публикация не должна оставлять .partial")
}

func TestVacuumDatabaseMissing(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Config{DBPath: filepath.Join(dir, "missing", "eho.db"), DBPassword: "db-password"}

	err := vacuumDatabase(cfg, filepath.Join(dir, "backup.db"), &bytes.Buffer{})
	require.ErrorContains(t, err, "database not found")
}

func TestVerifyBackupMissingFile(t *testing.T) {
	_, cfg := initResetTestDB(t)

	var out bytes.Buffer
	err := verifyBackupFile(cfg, filepath.Join(t.TempDir(), "missing.db"), &out)
	require.ErrorContains(t, err, "backup not found")
	assert.Empty(t, out.String())
}

func TestSaveBootstrapPasswordUsesDatabaseDirectory(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "data", "eho.db")
	t.Setenv("DB_PATH", dbPath)
	t.Setenv("BOOTSTRAP_PASSWORD_FILE", "")
	require.NoError(t, os.MkdirAll(filepath.Dir(dbPath), 0700))

	require.NoError(t, saveBootstrapPassword("secret-password"))

	path := config.BootstrapPasswordPath()
	assert.Equal(t, filepath.Join(dir, "data", config.BootstrapPasswordFile), path)
	info, err := os.Stat(path)
	require.NoError(t, err)
	if runtime.GOOS != "windows" {
		assert.Equal(t, os.FileMode(0600), info.Mode().Perm(), "bootstrap-файл должен быть доступен только владельцу")
	}
	content, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, "secret-password\n", string(content))
}

func TestResetAdminPasswordFirstUser(t *testing.T) {
	dbPath, cfg := initResetTestDB(t)
	require.NoError(t, auth.CreateUserWithMustChange("admin", "old-admin-password", false))
	require.NoError(t, auth.CreateUserWithMustChange("other", "old-other-password", false))

	var adminID, otherID int64
	require.NoError(t, database.GetDB().QueryRow(`SELECT id FROM users WHERE username = 'admin'`).Scan(&adminID))
	require.NoError(t, database.GetDB().QueryRow(`SELECT id FROM users WHERE username = 'other'`).Scan(&otherID))
	insertResetSession(t, "admin-token", adminID)
	insertResetSession(t, "other-token", otherID)
	require.NoError(t, database.GetDB().Close())

	var logBuf bytes.Buffer
	previousLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logBuf, nil)))
	t.Cleanup(func() { slog.SetDefault(previousLogger) })

	var out bytes.Buffer
	require.NoError(t, resetAdminPassword(cfg, "", &out))

	password := strings.TrimSpace(out.String())
	require.NotEmpty(t, password)
	assert.NotContains(t, logBuf.String(), password, "пароль не должен попадать в логи")

	reopenResetTestDB(t, dbPath, cfg.DBPassword)

	var (
		adminHash     string
		mustChange    int
		otherHash     string
		adminSessions int
		otherSessions int
	)
	require.NoError(t, database.GetDB().QueryRow(
		`SELECT password_hash, must_change_password FROM users WHERE id = ?`, adminID).
		Scan(&adminHash, &mustChange))
	require.NoError(t, database.GetDB().QueryRow(
		`SELECT password_hash FROM users WHERE id = ?`, otherID).Scan(&otherHash))
	require.NoError(t, database.GetDB().QueryRow(
		`SELECT COUNT(*) FROM sessions WHERE user_id = ?`, adminID).Scan(&adminSessions))
	require.NoError(t, database.GetDB().QueryRow(
		`SELECT COUNT(*) FROM sessions WHERE user_id = ?`, otherID).Scan(&otherSessions))

	assert.NoError(t, bcrypt.CompareHashAndPassword([]byte(adminHash), []byte(password)))
	assert.Equal(t, 1, mustChange, "после сброса пароль должен требовать смены")
	assert.Equal(t, 0, adminSessions, "все сессии сброшенного пользователя должны быть удалены")
	assert.NoError(t, bcrypt.CompareHashAndPassword([]byte(otherHash), []byte("old-other-password")),
		"без -user сбрасывается только первый пользователь")
	assert.Equal(t, 1, otherSessions, "сессии другого пользователя не трогаются")
}

func TestResetAdminPasswordNamedUser(t *testing.T) {
	dbPath, cfg := initResetTestDB(t)
	require.NoError(t, auth.CreateUserWithMustChange("admin", "old-admin-password", false))
	require.NoError(t, auth.CreateUserWithMustChange("other", "old-other-password", false))
	require.NoError(t, database.GetDB().Close())

	var out bytes.Buffer
	require.NoError(t, resetAdminPassword(cfg, "other", &out))
	password := strings.TrimSpace(out.String())
	require.NotEmpty(t, password)

	reopenResetTestDB(t, dbPath, cfg.DBPassword)

	var adminHash, otherHash string
	require.NoError(t, database.GetDB().QueryRow(`SELECT password_hash FROM users WHERE username = 'admin'`).Scan(&adminHash))
	require.NoError(t, database.GetDB().QueryRow(`SELECT password_hash FROM users WHERE username = 'other'`).Scan(&otherHash))
	assert.NoError(t, bcrypt.CompareHashAndPassword([]byte(adminHash), []byte("old-admin-password")))
	assert.NoError(t, bcrypt.CompareHashAndPassword([]byte(otherHash), []byte(password)))
}

func TestResetAdminPasswordUnknownUser(t *testing.T) {
	_, cfg := initResetTestDB(t)
	require.NoError(t, auth.CreateUserWithMustChange("admin", "old-admin-password", false))
	require.NoError(t, database.GetDB().Close())

	var out bytes.Buffer
	err := resetAdminPassword(cfg, "ghost", &out)
	require.ErrorContains(t, err, `user "ghost" not found`)
	assert.Empty(t, out.String())
}

func TestResetAdminPasswordMissingDatabase(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "missing", "eho.db")

	var out bytes.Buffer
	err := resetAdminPassword(config.Config{DBPath: dbPath, DBPassword: "db-password"}, "", &out)
	require.ErrorContains(t, err, "database not found")
	assert.Empty(t, out.String())
	_, statErr := os.Stat(dbPath)
	assert.True(t, os.IsNotExist(statErr), "сброс не должен создавать пустую базу")
}

func TestResetAdminPasswordWrongPassword(t *testing.T) {
	dbPath, _ := initResetTestDB(t)
	require.NoError(t, auth.CreateUserWithMustChange("admin", "old-admin-password", false))
	require.NoError(t, database.GetDB().Close())

	var out bytes.Buffer
	err := resetAdminPassword(config.Config{DBPath: dbPath, DBPassword: "wrong-db-password"}, "", &out)
	require.Error(t, err)
	assert.Empty(t, out.String(), "пароль не печатается, если база не открылась")
}

func TestClassifyDatabaseOpenError(t *testing.T) {
	wrongPassword := fmt.Errorf("storage: ping: %w: file is not a database", database.ErrNotADatabase)

	message, code := classifyDatabaseOpenError(true, wrongPassword)
	assert.Equal(t, 78, code, "неверный пароль при существующем файле — EX_CONFIG")
	assert.Contains(t, message, "изменился DB_PASSWORD")
	assert.Contains(t, message, "Ничего не пересоздавайте")

	message, code = classifyDatabaseOpenError(false, wrongPassword)
	assert.Equal(t, 1, code, "новую базу с неверным паролем не создаём, но это не EX_CONFIG")
	assert.Equal(t, "failed to open database", message)

	message, code = classifyDatabaseOpenError(true, errors.New("permission denied"))
	assert.Equal(t, 1, code)
	assert.Equal(t, "failed to open database", message)
}

func TestSleepIfConfigError(t *testing.T) {
	var slept []time.Duration
	record := func(d time.Duration) { slept = append(slept, d) }

	sleepIfConfigError(exitConfig, record)
	require.Len(t, slept, 1, "перед выходом с EX_CONFIG нужна пауза")
	assert.Equal(t, 30*time.Second, slept[0])
	assert.Equal(t, 30*time.Second, configExitDelay)

	sleepIfConfigError(1, record)
	assert.Len(t, slept, 1, "для обычных ошибок паузы нет")
}

func TestEnsureAdminUserIgnoresAdminPasswordWhenUsersExist(t *testing.T) {
	initResetTestDB(t)
	require.NoError(t, auth.CreateUserWithMustChange("admin", "existing-password", false))

	var logBuf bytes.Buffer
	previousLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logBuf, nil)))
	t.Cleanup(func() { slog.SetDefault(previousLogger) })

	const adminPassword = "env-admin-password-123"
	generated, err := ensureAdminUser(config.Config{AdminUsername: "admin", AdminPassword: adminPassword})
	require.NoError(t, err)
	assert.False(t, generated)

	logs := logBuf.String()
	assert.Contains(t, logs, "ADMIN_PASSWORD игнорируется: администратор уже создан")
	assert.NotContains(t, logs, adminPassword, "значение ADMIN_PASSWORD не должно попадать в лог")
}

func TestEnsureAdminUserReplacesStaleBootstrapPassword(t *testing.T) {
	dbPath, cfg := initResetTestDB(t)
	cfg.AdminUsername = "admin"
	t.Setenv("DB_PATH", dbPath)
	t.Setenv("BOOTSTRAP_PASSWORD_FILE", "")
	path := config.BootstrapPasswordPath()
	require.NoError(t, os.WriteFile(path, []byte("stale-password\n"), 0600))

	generated, err := ensureAdminUser(cfg)
	require.NoError(t, err)
	assert.True(t, generated)

	data, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.NotEqual(t, "stale-password\n", string(data))
	assert.NoError(t, auth.ValidatePassword(strings.TrimSpace(string(data))))
}

func TestEnsureAdminUserRejectsInvalidConfiguredPassword(t *testing.T) {
	for _, tc := range []struct {
		name     string
		password string
	}{
		{name: "too short", password: "short"},
		{name: "too long", password: strings.Repeat("я", 37)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dbPath, _ := initResetTestDB(t)
			t.Setenv("DB_PATH", dbPath)
			t.Setenv("BOOTSTRAP_PASSWORD_FILE", "")
			_, err := ensureAdminUser(config.Config{AdminUsername: "admin", AdminPassword: tc.password})
			require.Error(t, err)
			assert.Contains(t, err.Error(), "ADMIN_PASSWORD")
		})
	}
}

func TestValidatePasswordUsesRuneAndByteLimits(t *testing.T) {
	assert.ErrorContains(t, auth.ValidatePassword("яБвгдеж"), "8 символов")
	assert.ErrorContains(t, auth.ValidatePassword(strings.Repeat("я", 37)), "72 байт")
	assert.NoError(t, auth.ValidatePassword(strings.Repeat("я", 36)))
	assert.NoError(t, auth.ValidatePassword("12345678"))
}

func TestMethodsRejectsWrongMethodAndSetsAllow(t *testing.T) {
	called := false
	handler := methods(http.MethodPost, func(http.ResponseWriter, *http.Request) { called = true })
	wrong := httptest.NewRecorder()
	handler.ServeHTTP(wrong, httptest.NewRequest(http.MethodGet, "/api/action", nil))
	assert.Equal(t, http.StatusMethodNotAllowed, wrong.Code)
	assert.Equal(t, http.MethodPost, wrong.Header().Get("Allow"))
	assert.False(t, called)

	ok := httptest.NewRecorder()
	handler.ServeHTTP(ok, httptest.NewRequest(http.MethodPost, "/api/action", nil))
	assert.Equal(t, http.StatusOK, ok.Code)
	assert.True(t, called)
}

func TestExactPathOnlyServesRoot(t *testing.T) {
	called := false
	handler := exactPath("/", func(http.ResponseWriter, *http.Request) { called = true })
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/not-found", nil))
	assert.Equal(t, http.StatusNotFound, rr.Code)
	assert.False(t, called)

	rr = httptest.NewRecorder()
	handler.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/", nil))
	assert.True(t, called)
}

func TestBrowserURLUsesLoopbackForWildcardListenAddress(t *testing.T) {
	for addr, want := range map[string]string{
		"0.0.0.0:3000":   "http://127.0.0.1:3000",
		":3000":          "http://127.0.0.1:3000",
		"[::]:3000":      "http://127.0.0.1:3000",
		"0.0.0.0":        "http://127.0.0.1",
		"127.0.0.1:3000": "http://127.0.0.1:3000",
	} {
		assert.Equal(t, want, browserURL(addr), addr)
	}
}

func TestShutdownCancelsSSEAndWaitsForRegularRequest(t *testing.T) {
	sseCtx, cancelSSE := context.WithCancel(context.Background())
	defer cancelSSE()

	sseDone := make(chan struct{})
	regularStarted := make(chan struct{})
	regularRelease := make(chan struct{})
	released := false
	defer func() {
		if !released {
			close(regularRelease)
		}
	}()

	mux := http.NewServeMux()
	mux.HandleFunc("/events", sseShutdownHandler(sseCtx, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
		close(sseDone)
	}))
	mux.HandleFunc("/slow", func(w http.ResponseWriter, r *http.Request) {
		close(regularStarted)
		<-regularRelease
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})

	server := newHTTPServer("127.0.0.1:0", mux)
	listener, err := net.Listen("tcp", server.Addr)
	require.NoError(t, err)
	serveDone := make(chan error, 1)
	go func() { serveDone <- server.Serve(listener) }()

	sseResponse, err := http.Get("http://" + listener.Addr().String() + "/events")
	require.NoError(t, err)
	defer sseResponse.Body.Close()

	type regularResult struct {
		status int
		err    error
	}
	regularResultCh := make(chan regularResult, 1)
	go func() {
		response, err := http.Get("http://" + listener.Addr().String() + "/slow")
		if err != nil {
			regularResultCh <- regularResult{err: err}
			return
		}
		defer response.Body.Close()
		regularResultCh <- regularResult{status: response.StatusCode}
	}()

	select {
	case <-regularStarted:
	case <-time.After(time.Second):
		t.Fatal("обычный запрос не начался")
	}

	cancelSSE()
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer shutdownCancel()
	shutdownDone := make(chan error, 1)
	go func() { shutdownDone <- server.Shutdown(shutdownCtx) }()

	select {
	case <-sseDone:
	case <-time.After(time.Second):
		t.Fatal("открытый SSE-запрос не завершился при остановке сервера")
	}
	select {
	case err := <-shutdownDone:
		t.Fatalf("Shutdown завершился до ответа обычному запросу: %v", err)
	case <-time.After(100 * time.Millisecond):
	}

	close(regularRelease)
	released = true
	select {
	case result := <-regularResultCh:
		require.NoError(t, result.err)
		assert.Equal(t, http.StatusOK, result.status, "обычный запрос должен получить ответ")
	case <-time.After(2 * time.Second):
		t.Fatal("обычный запрос не получил ответ")
	}
	require.NoError(t, <-shutdownDone)
	assert.ErrorIs(t, <-serveDone, http.ErrServerClosed)
}

func initResetTestDB(t *testing.T) (string, config.Config) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "reset-test.db")
	password := "reset-db-password"
	require.NoError(t, database.Init(database.Config{Path: dbPath, Password: password}))
	t.Cleanup(func() {
		if db := database.GetDB(); db != nil {
			_ = db.Close()
		}
	})
	return dbPath, config.Config{DBPath: dbPath, DBPassword: password}
}

func reopenResetTestDB(t *testing.T, dbPath, password string) {
	t.Helper()
	require.NoError(t, database.Init(database.Config{Path: dbPath, Password: password}))
	t.Cleanup(func() {
		if db := database.GetDB(); db != nil {
			_ = db.Close()
		}
	})
}

func insertResetSession(t *testing.T, token string, userID int64) {
	t.Helper()
	_, err := database.GetDB().Exec(
		`INSERT INTO sessions(token, user_id, expires_at) VALUES(?, ?, ?)`,
		auth.HashToken(token), userID, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
	require.NoError(t, err)
}
