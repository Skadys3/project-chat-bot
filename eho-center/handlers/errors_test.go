//go:build cgo

package handlers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"eho-center/auth"
	database "eho-center/database_module"
	"eho-center/internal/config"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Ошибки БД и Excel не должны попадать в ответ: наружу уходит общий текст,
// подробности остаются в логах.

func TestGetSearchHidesDatabaseErrors(t *testing.T) {
	initHandlersDB(t)
	require.NoError(t, database.GetDB().Close())

	req := httptest.NewRequest(http.MethodGet, "/db/get_search", nil)
	rr := httptest.NewRecorder()
	GetSearch(rr, req)

	require.Equal(t, http.StatusInternalServerError, rr.Code)
	assert.NotContains(t, rr.Body.String(), "sql:")
	assert.NotContains(t, rr.Body.String(), "database")
	assert.Contains(t, rr.Body.String(), "Ошибка поиска чатов")
}

func TestExportExcelHidesInternalErrors(t *testing.T) {
	initHandlersDB(t)
	require.NoError(t, database.GetDB().Close())

	req := httptest.NewRequest(http.MethodGet, "/api/export/excel?table=chats", nil)
	rr := httptest.NewRecorder()
	ExportExcel(rr, req)

	require.Equal(t, http.StatusInternalServerError, rr.Code)
	assert.NotContains(t, rr.Body.String(), "sql:")
	assert.Contains(t, rr.Body.String(), "Ошибка экспорта")
}

func TestImportExcelHidesInternalErrors(t *testing.T) {
	initHandlersDB(t)

	workbook := buildWorkbook(t, [][]any{
		{"id", "address", "street", "house", "uk"},
		{"-12345678901234", "Address", "Street", "1", "UK"},
	})
	req := multipartRequest(t, "file", "chats.xlsx", workbook)
	req.URL.RawQuery = "confirm=true"
	require.NoError(t, database.GetDB().Close())

	rr := httptest.NewRecorder()
	ImportExcel(rr, req)

	require.Equal(t, http.StatusInternalServerError, rr.Code)
	assert.NotContains(t, rr.Body.String(), "sql:")
	assert.Contains(t, rr.Body.String(), "ошибка сохранения данных")
}

func TestChangePasswordRemovesBootstrapFile(t *testing.T) {
	initHandlersDB(t)

	dir := t.TempDir()
	t.Chdir(dir)
	dbPath := filepath.Join(dir, "data", "eho.db")
	t.Setenv("DB_PATH", dbPath)
	t.Setenv("BOOTSTRAP_PASSWORD_FILE", "")
	require.NoError(t, os.MkdirAll(filepath.Dir(dbPath), 0700))
	path := config.BootstrapPasswordPath()
	require.Equal(t, filepath.Join(dir, "data", config.BootstrapPasswordFile), path)
	require.NoError(t, os.WriteFile(path, []byte("temporary-password\n"), 0600))

	body, err := json.Marshal(map[string]string{
		"old_password": "batch-password",
		"new_password": "new-password-123",
	})
	require.NoError(t, err)

	rr := httptest.NewRecorder()
	auth.RequireAuth(ChangePassword)(rr, newAuthorizedRequest(t, http.MethodPost, "/api/change-password", body))

	require.Equal(t, http.StatusOK, rr.Code)
	assert.NoFileExists(t, path, "временный пароль не должен оставаться на диске")
}

func TestGetMessagesHidesDatabaseErrors(t *testing.T) {
	initHandlersDB(t)
	require.NoError(t, database.GetDB().Close())

	req := httptest.NewRequest(http.MethodGet, "/db/get_messages", nil)
	rr := httptest.NewRecorder()
	GetMessages(rr, req)

	require.Equal(t, http.StatusInternalServerError, rr.Code)
	assert.NotContains(t, rr.Body.String(), "sql:")
	assert.NotContains(t, rr.Body.String(), "database")
	assert.Contains(t, rr.Body.String(), "Ошибка поиска сообщений")
}

func TestAddChatHidesDatabaseErrors(t *testing.T) {
	initHandlersDB(t)
	require.NoError(t, database.GetDB().Close())

	body, err := json.Marshal(map[string]string{
		"chatid": "chat-1", "address": "Address", "street": "Street", "house": "1", "uk": "UK",
	})
	require.NoError(t, err)

	req := httptest.NewRequest(http.MethodPost, "/db/add_chat", strings.NewReader(string(body)))
	rr := httptest.NewRecorder()
	AddChatToDb(rr, req)

	require.Equal(t, http.StatusInternalServerError, rr.Code)
	assert.NotContains(t, rr.Body.String(), "sql:")
	assert.NotContains(t, rr.Body.String(), "database")
	assert.Contains(t, rr.Body.String(), "Ошибка поиска чата")
}

func TestAddAndEditChatRejectWhitespaceRequiredFields(t *testing.T) {
	initHandlersDB(t)

	addBody := `{"chatid":"chat-empty","address":" Address ","street":"   ","house":"1","uk":"UK"}`
	addReq := httptest.NewRequest(http.MethodPost, "/db/add_chat", strings.NewReader(addBody))
	addRR := httptest.NewRecorder()
	AddChatToDb(addRR, addReq)
	require.Equal(t, http.StatusBadRequest, addRR.Code)
	assert.False(t, decodeBody(t, addRR)["success"].(bool))

	require.NoError(t, database.AddChat("chat-existing", "Address", "Street", "1", "UK"))
	editBody := `{"chatid":"chat-existing","address":"   ","street":"Street","house":"1","uk":"UK"}`
	editReq := httptest.NewRequest(http.MethodPost, "/db/edit_chat", strings.NewReader(editBody))
	editRR := httptest.NewRecorder()
	EditChatToDb(editRR, editReq)
	require.Equal(t, http.StatusBadRequest, editRR.Code)
	assert.False(t, decodeBody(t, editRR)["success"].(bool))
}

func TestDecodeErrorsAreGenericAndRespectBodyLimit(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/db/add_chat", strings.NewReader(`{"chatid":`))
	rr := httptest.NewRecorder()
	AddChatToDb(rr, req)

	require.Equal(t, http.StatusBadRequest, rr.Code)
	assert.Contains(t, rr.Body.String(), "Некорректный JSON")
	assert.NotContains(t, rr.Body.String(), "unexpected end")

	limited := httptest.NewRequest(http.MethodPost, "/db/add_chat", strings.NewReader(`{"chatid":"1"}`))
	rr = httptest.NewRecorder()
	limited.Body = http.MaxBytesReader(rr, limited.Body, 4)
	AddChatToDb(rr, limited)

	require.Equal(t, http.StatusRequestEntityTooLarge, rr.Code)
	assert.Contains(t, rr.Body.String(), "Некорректный JSON")
}
