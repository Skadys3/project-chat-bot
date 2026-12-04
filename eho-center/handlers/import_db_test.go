//go:build cgo

package handlers

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"eho-center/auth"
	database "eho-center/database_module"
	"eho-center/ratelimit"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/xuri/excelize/v2"
)

func initHandlersDB(t *testing.T) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "handlers-test.db")
	require.NoError(t, database.Init(database.Config{Path: path, Password: "test-db-password"}))
	t.Cleanup(func() {
		if db := database.GetDB(); db != nil {
			_ = db.Close()
		}
	})
}

func resetPasswordLimiter(t *testing.T) {
	t.Helper()
	original := passwordLimiter
	passwordLimiter = ratelimit.New(15 * time.Minute)
	t.Cleanup(func() {
		passwordLimiter.Stop()
		passwordLimiter = original
	})
}

func loginHTTPRequest(username, password string) *http.Request {
	body, _ := json.Marshal(map[string]string{"username": username, "password": password})
	req := httptest.NewRequest(http.MethodPost, "/api/login", bytes.NewReader(body))
	req.RemoteAddr = "198.51.100.7:12345"
	return req
}

func TestLoginAPISuccessAndFailure(t *testing.T) {
	initHandlersDB(t)
	resetLoginLimiter(t)
	require.NoError(t, auth.CreateUser("carol", "correct-password"))

	success := httptest.NewRecorder()
	LoginAPI(success, loginHTTPRequest("carol", "correct-password"))
	require.Equal(t, http.StatusOK, success.Code)

	var payload map[string]any
	require.NoError(t, json.Unmarshal(success.Body.Bytes(), &payload))
	assert.Equal(t, true, payload["success"])
	assert.Equal(t, false, payload["must_change_password"])

	var sessionCookie *http.Cookie
	for _, cookie := range success.Result().Cookies() {
		if cookie.Name == auth.SessionCookieName {
			sessionCookie = cookie
		}
	}
	require.NotNil(t, sessionCookie)
	assert.NotEmpty(t, sessionCookie.Value)
	assert.True(t, sessionCookie.HttpOnly)

	wrong := httptest.NewRecorder()
	LoginAPI(wrong, loginHTTPRequest("carol", "wrong-password"))
	assert.Equal(t, http.StatusUnauthorized, wrong.Code)

	var wrongBody map[string]any
	require.NoError(t, json.Unmarshal(wrong.Body.Bytes(), &wrongBody))
	assert.Equal(t, "INVALID_CREDENTIALS", wrongBody["code"])

	unknown := httptest.NewRecorder()
	LoginAPI(unknown, loginHTTPRequest("nobody", "correct-password"))
	assert.Equal(t, http.StatusUnauthorized, unknown.Code)
}

func TestImportExcelWritesAndUpdatesRows(t *testing.T) {
	initHandlersDB(t)

	initial := buildWorkbook(t, [][]any{
		{"id", "address", "street", "house", "uk"},
		{"chat-1", "Address 1", "Street 1", "1", "UK-1"},
		{"chat-2", "Address 2", "Street 2", "2", "UK-2"},
	})
	initialReq := multipartRequest(t, "file", "initial.xlsx", initial)
	initialReq.URL.RawQuery = "confirm=true"
	rr := httptest.NewRecorder()
	ImportExcel(rr, initialReq)
	require.Equal(t, http.StatusOK, rr.Code)

	var firstResult map[string]any
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &firstResult))
	assert.Equal(t, true, firstResult["success"])
	assert.EqualValues(t, 2, firstResult["added"])
	assert.EqualValues(t, 0, firstResult["updated"])

	updatedContent := buildWorkbook(t, [][]any{
		{"id", "address", "street", "house", "uk"},
		{"chat-1", "New address", "Street 1", "1", "UK-1"},
		{"chat-2", "Address 2", "Street 2", "2", "UK-2"},
	})
	updatedReq := multipartRequest(t, "file", "updated.xlsx", updatedContent)
	updatedReq.URL.RawQuery = "confirm=true"
	rr = httptest.NewRecorder()
	ImportExcel(rr, updatedReq)
	require.Equal(t, http.StatusOK, rr.Code)

	var secondResult map[string]any
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &secondResult))
	assert.EqualValues(t, 0, secondResult["added"])
	assert.EqualValues(t, 2, secondResult["updated"])

	chats, total, err := database.GetChatsPage("chat-1", "", "", "", "", 1, 0)
	require.NoError(t, err)
	assert.Equal(t, 1, total)
	require.Len(t, chats, 1)
	assert.Equal(t, "New address", chats[0].Address)

	withError := buildWorkbook(t, [][]any{
		{"id", "address", "street", "house", "uk"},
		{"chat-3", "Should not be saved", "Street", "3", "UK-3"},
		{"short"},
	})
	rr = httptest.NewRecorder()
	ImportExcel(rr, multipartRequest(t, "file", "with-error.xlsx", withError))
	assert.Equal(t, http.StatusBadRequest, rr.Code)

	_, total, err = database.GetChatsPage("", "", "", "", "", 10, 0)
	require.NoError(t, err)
	assert.Equal(t, 2, total, "при ошибке импорт не должен частично записывать строки")
}

func TestExportExcelChats(t *testing.T) {
	initHandlersDB(t)
	require.NoError(t, database.AddChat("c1", "Address", "Street", "1", "UK"))

	req := httptest.NewRequest(http.MethodGet, "/api/export/excel?table=chats", nil)
	rr := httptest.NewRecorder()
	ExportExcel(rr, req)

	require.Equal(t, http.StatusOK, rr.Code)
	assert.Contains(t, rr.Header().Get("Content-Type"), "spreadsheetml.sheet")
	assert.Contains(t, rr.Header().Get("Content-Disposition"), "chats_")

	file, err := excelize.OpenReader(bytes.NewReader(rr.Body.Bytes()))
	require.NoError(t, err)
	defer file.Close()
	rows, err := file.GetRows(file.GetSheetName(0))
	require.NoError(t, err)
	require.Len(t, rows, 2)
	assert.Equal(t, []string{"id", "address", "street", "house", "uk"}, rows[0])
	assert.Equal(t, "c1", rows[1][0])
	assert.Equal(t, "Address", rows[1][1])

	unknownReq := httptest.NewRequest(http.MethodGet, "/api/export/excel?table="+strings.Repeat("x", 3), nil)
	unknownRecorder := httptest.NewRecorder()
	ExportExcel(unknownRecorder, unknownReq)
	assert.Equal(t, http.StatusBadRequest, unknownRecorder.Code)
}

func TestImportExcelPreviewDoesNotWrite(t *testing.T) {
	initHandlersDB(t)
	content := buildWorkbook(t, [][]any{
		{"id", "address", "street", "house", "uk"},
		{"chat-preview", "Address", "Street", "1", "UK"},
	})

	// Без confirm импорт обязан остаться предпросмотром и ничего не писать.
	for _, query := range []string{"", "confirm=false", "confirm=1x"} {
		preview := multipartRequest(t, "file", "preview.xlsx", content)
		preview.URL.RawQuery = query
		rr := httptest.NewRecorder()
		ImportExcel(rr, preview)
		require.Equal(t, http.StatusOK, rr.Code)

		var previewPayload struct {
			Success bool `json:"success"`
			Preview bool `json:"preview"`
			Rows    int  `json:"rows"`
			Added   int  `json:"added"`
			Updated int  `json:"updated"`
		}
		require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &previewPayload))
		assert.True(t, previewPayload.Success)
		assert.True(t, previewPayload.Preview, "query=%q", query)
		assert.Equal(t, 1, previewPayload.Rows)
		assert.Equal(t, 1, previewPayload.Added)
		assert.Equal(t, 0, previewPayload.Updated)

		_, total, err := database.GetChatsPage("", "", "", "", "", 10, 0)
		require.NoError(t, err)
		assert.Zero(t, total, "предпросмотр не должен писать в БД (query=%q)", query)
	}

	apply := multipartRequest(t, "file", "preview.xlsx", content)
	apply.URL.RawQuery = "confirm=true"
	rr := httptest.NewRecorder()
	ImportExcel(rr, apply)
	require.Equal(t, http.StatusOK, rr.Code)
	assert.EqualValues(t, 1, decodeBody(t, rr)["added"])

	_, total, err := database.GetChatsPage("", "", "", "", "", 10, 0)
	require.NoError(t, err)
	assert.Equal(t, 1, total)
}

func TestLoginLimiterCountsOnlyFailedAttempts(t *testing.T) {
	initHandlersDB(t)
	resetLoginLimiter(t)
	require.NoError(t, auth.CreateUser("dave", "correct-password"))

	for i := 0; i < 10; i++ {
		rr := httptest.NewRecorder()
		LoginAPI(rr, loginHTTPRequest("dave", "correct-password"))
		require.Equal(t, http.StatusOK, rr.Code, "успешный вход не должен расходовать лимит")
	}

	for i := 0; i < 5; i++ {
		rr := httptest.NewRecorder()
		LoginAPI(rr, loginHTTPRequest("dave", "wrong-password"))
		require.Equal(t, http.StatusUnauthorized, rr.Code)
	}

	rr := httptest.NewRecorder()
	LoginAPI(rr, loginHTTPRequest("dave", "correct-password"))
	assert.Equal(t, http.StatusTooManyRequests, rr.Code, "пять неудач исчерпывают лимит")
}

func TestChangePasswordRateLimited(t *testing.T) {
	initHandlersDB(t)
	resetPasswordLimiter(t)
	require.NoError(t, auth.CreateUser("erin", "correct-password"))

	user, err := auth.UserByUsername("erin")
	require.NoError(t, err)
	token := "change-password-session"
	_, err = database.GetDB().Exec(
		`INSERT INTO sessions(token, user_id, expires_at) VALUES(?, ?, ?)`,
		auth.HashToken(token), user.ID, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
	require.NoError(t, err)

	request := func() *httptest.ResponseRecorder {
		body, _ := json.Marshal(map[string]string{
			"old_password": "wrong-password",
			"new_password": "brand-new-password",
		})
		req := httptest.NewRequest(http.MethodPost, "/api/change_password", bytes.NewReader(body))
		req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: token})
		rr := httptest.NewRecorder()
		auth.RequireAuth(ChangePassword)(rr, req)
		return rr
	}

	for i := 0; i < 5; i++ {
		require.Equal(t, http.StatusBadRequest, request().Code)
	}
	assert.Equal(t, http.StatusTooManyRequests, request().Code)
	assert.Equal(t, "900", request().Header().Get("Retry-After"))
}

func TestChangePasswordRejectsPasswordOverBcryptLimit(t *testing.T) {
	initHandlersDB(t)
	body, err := json.Marshal(map[string]string{
		"old_password": "batch-password",
		"new_password": strings.Repeat("я", 37),
	})
	require.NoError(t, err)
	req := newAuthorizedRequest(t, http.MethodPost, "/api/change-password", body)
	rr := httptest.NewRecorder()
	auth.RequireAuth(ChangePassword)(rr, req)

	require.Equal(t, http.StatusBadRequest, rr.Code)
	assert.Contains(t, rr.Body.String(), "72 байт")
}
