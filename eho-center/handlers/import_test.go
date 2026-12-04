package handlers

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/xuri/excelize/v2"
)

func buildWorkbook(t *testing.T, rows [][]any) []byte {
	t.Helper()
	file := excelize.NewFile()
	defer file.Close()

	for i, row := range rows {
		cell, err := excelize.CoordinatesToCellName(1, i+1)
		require.NoError(t, err)
		require.NoError(t, file.SetSheetRow("Sheet1", cell, &row))
	}
	buffer, err := file.WriteToBuffer()
	require.NoError(t, err)
	return buffer.Bytes()
}

func multipartRequest(t *testing.T, fieldName, fileName string, content []byte) *http.Request {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	part, err := writer.CreateFormFile(fieldName, fileName)
	require.NoError(t, err)
	_, err = part.Write(content)
	require.NoError(t, err)
	require.NoError(t, writer.Close())

	req := httptest.NewRequest(http.MethodPost, "/api/import/excel", &body)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	return req
}

func TestReadImportRowsValidatesAndNormalizes(t *testing.T) {
	content := buildWorkbook(t, [][]any{
		{"id", "address", "street", "house", "uk"},
		{" chat-1 ", "Address 1", "Street 1", "1", "UK-1"},
		{"chat-2", "Address 2", "Street 2", "2", "UK-2"},
		{"chat-1", "Duplicate", "Street", "3", "UK-1"},
		{"bad id", "Address 4", "Street 4", "4", "UK-1"},
		{"short"},
	})

	file, err := excelize.OpenReader(bytes.NewReader(content))
	require.NoError(t, err)
	defer file.Close()
	rows, err := file.Rows(file.GetSheetName(0))
	require.NoError(t, err)
	defer rows.Close()

	records, rowErrors, err := readImportRows(rows)
	require.NoError(t, err)
	require.Len(t, records, 2)
	assert.Equal(t, "chat-1", records[0].id)
	assert.Equal(t, "Address 1", records[0].address)
	assert.Equal(t, "chat-2", records[1].id)

	require.Len(t, rowErrors, 3)
	assert.Equal(t, 4, rowErrors[0].Row)
	assert.Contains(t, rowErrors[0].Error, "дубликат")
	assert.Equal(t, 5, rowErrors[1].Row)
	assert.Contains(t, rowErrors[1].Error, "пробелы")
	assert.Equal(t, 6, rowErrors[2].Row)
	assert.Contains(t, rowErrors[2].Error, "5 колонок")
}

func TestImportExcelRejectsBrokenFile(t *testing.T) {
	req := multipartRequest(t, "file", "broken.xlsx", []byte("this is not an excel workbook"))
	rr := httptest.NewRecorder()

	ImportExcel(rr, req)

	assert.Equal(t, http.StatusBadRequest, rr.Code)
	assert.Contains(t, rr.Body.String(), "Excel")
	var payload map[string]any
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &payload))
	assert.Equal(t, false, payload["success"])
	assert.NotEmpty(t, payload["error"])
}

func TestImportExcelReturnsRowErrorReport(t *testing.T) {
	content := buildWorkbook(t, [][]any{
		{"id", "address", "street", "house", "uk"},
		{"chat-1", "Address", "Street", "1", "UK"},
		{"short"},
	})
	req := multipartRequest(t, "file", "with-errors.xlsx", content)
	rr := httptest.NewRecorder()

	ImportExcel(rr, req)

	require.Equal(t, http.StatusBadRequest, rr.Code)
	var payload struct {
		Success bool `json:"success"`
		Rows    int  `json:"rows"`
		Errors  []struct {
			Row   int    `json:"row"`
			Error string `json:"error"`
		} `json:"errors"`
	}
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &payload))
	assert.False(t, payload.Success)
	assert.Equal(t, 0, payload.Rows)
	require.Len(t, payload.Errors, 1)
	assert.Equal(t, 3, payload.Errors[0].Row)
	assert.Contains(t, payload.Errors[0].Error, "5 колонок")
}

func TestImportExcelRejectsBlankRequiredFieldsAndCapsErrors(t *testing.T) {
	content := buildWorkbook(t, [][]any{
		{"id", "address", "street", "house", "uk"},
		{"chat-1", "Address", "Street", "   ", "UK"},
	})
	rr := httptest.NewRecorder()
	ImportExcel(rr, multipartRequest(t, "file", "blank-field.xlsx", content))
	require.Equal(t, http.StatusBadRequest, rr.Code)
	var payload map[string]any
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &payload))
	assert.Equal(t, false, payload["success"])
	assert.NotEmpty(t, payload["errors"])

	var rowErrors []importRowError
	for i := 0; i < maxImportErrors+5; i++ {
		rowErrors = appendImportError(rowErrors, i+1, "invalid")
	}
	assert.Len(t, rowErrors, maxImportErrors)
	assert.False(t, exceedsImportRowLimit(maxImportRows+1))
	assert.True(t, exceedsImportRowLimit(maxImportRows+2))
}

func TestImportExcelRequiresFileField(t *testing.T) {
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	require.NoError(t, writer.WriteField("other", "value"))
	require.NoError(t, writer.Close())

	req := httptest.NewRequest(http.MethodPost, "/api/import/excel", &body)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	rr := httptest.NewRecorder()

	ImportExcel(rr, req)

	assert.Equal(t, http.StatusBadRequest, rr.Code)
	assert.Contains(t, rr.Body.String(), "поле file")
}

func TestExportExcelRejectsUnknownTable(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/api/export/excel?table=users", nil)
	rr := httptest.NewRecorder()

	ExportExcel(rr, req)

	assert.Equal(t, http.StatusBadRequest, rr.Code)
	assert.Contains(t, rr.Body.String(), "chats или messages")
}
func TestOpenImportWorkbookEnforcesUnzipLimit(t *testing.T) {
	workbook := buildWorkbook(t, [][]any{
		{"id", "address", "street", "house", "uk"},
		{"chat-1", "Address", "Street", "1", "UK"},
	})

	_, err := openImportWorkbook(bytes.NewReader(workbook), 64)
	assert.Error(t, err, "файл больше лимита распаковки должен отклоняться")

	file, err := openImportWorkbook(bytes.NewReader(workbook), 0)
	require.NoError(t, err)
	require.NoError(t, file.Close())
}

func TestImportRejectsInvalidHeader(t *testing.T) {
	content := buildWorkbook(t, [][]any{
		{"код", "адрес", "улица", "дом", "ук"},
		{"chat-1", "Address", "Street", "1", "UK"},
	})
	rr := httptest.NewRecorder()

	ImportExcel(rr, multipartRequest(t, "file", "bad-header.xlsx", content))

	require.Equal(t, http.StatusBadRequest, rr.Code)
	var payload struct {
		Success bool `json:"success"`
		Rows    int  `json:"rows"`
		Errors  []struct {
			Row   int    `json:"row"`
			Error string `json:"error"`
		} `json:"errors"`
	}
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &payload))
	assert.False(t, payload.Success)
	assert.Zero(t, payload.Rows)
	require.Len(t, payload.Errors, 1)
	assert.Equal(t, 1, payload.Errors[0].Row)
	assert.Contains(t, payload.Errors[0].Error, "заголовок")
}

func TestImportXMLSizeLimitIsCapped(t *testing.T) {
	assert.EqualValues(t, 16<<20, importXMLSizeLimit(0))
	assert.EqualValues(t, 16<<20, importXMLSizeLimit(256<<20))
	assert.EqualValues(t, 64, importXMLSizeLimit(64))
}
