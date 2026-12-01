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

	"eho-center-legacy/auth"
	database "eho-center-legacy/database_module"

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
		if cookie.Name == "session_token" {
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
	rr := httptest.NewRecorder()
	ImportExcel(rr, multipartRequest(t, "file", "initial.xlsx", initial))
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
	rr = httptest.NewRecorder()
	ImportExcel(rr, multipartRequest(t, "file", "updated.xlsx", updatedContent))
	require.Equal(t, http.StatusOK, rr.Code)

	var secondResult map[string]any
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &secondResult))
	assert.EqualValues(t, 0, secondResult["added"])
	assert.EqualValues(t, 2, secondResult["updated"])

	chats, total, err := database.GetChatsPage("chat-1", "", "", "", 1, 0)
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

	_, total, err = database.GetChatsPage("", "", "", "", 10, 0)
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
