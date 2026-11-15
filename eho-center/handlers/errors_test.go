//go:build cgo

package handlers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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
	path := filepath.Join(dir, config.BootstrapPasswordFile)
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
