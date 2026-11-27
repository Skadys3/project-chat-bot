// handlers/import.go
package handlers

import (
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	database "eho-center/database_module"
	"eho-center/util"

	"github.com/xuri/excelize/v2"
)

const (
	// maxImportUnzipBytes ограничивает распакованный размер xlsx: защита
	// от zip-бомбы, когда маленький файл разворачивается в гигабайты.
	maxImportUnzipBytes = 256 << 20
	// maxImportXMLBytes ограничивает XML листа, удерживаемый в памяти;
	// более крупный XML excelize выгружает во временные файлы.
	maxImportXMLBytes = 16 << 20
	maxImportRows     = 20_000
	maxImportErrors   = 100
)

// openImportWorkbook открывает xlsx с ограничениями распаковки.
func openImportWorkbook(r io.Reader, unzipLimit int64) (*excelize.File, error) {
	if unzipLimit <= 0 {
		unzipLimit = maxImportUnzipBytes
	}
	return excelize.OpenReader(r, excelize.Options{
		UnzipSizeLimit:    unzipLimit,
		UnzipXMLSizeLimit: importXMLSizeLimit(unzipLimit),
	})
}

// importXMLSizeLimit ограничивает XML листа 16 МБ независимо от общего
// лимита распаковки: крупный XML excelize выгружает во временные файлы.
func importXMLSizeLimit(unzipLimit int64) int64 {
	if unzipLimit <= 0 {
		unzipLimit = maxImportUnzipBytes
	}
	return min(unzipLimit, int64(maxImportXMLBytes))
}

// importRowError — ошибка конкретной строки Excel.
type importRowError struct {
	Row   int    `json:"row"`
	Error string `json:"error"`
}

// importRow — уже проверенная строка, готовая к записи.
type importRow struct {
	id      string
	address string
	street  string
	house   string
	uk      string
}

func validateChatFields(id, address, street, house, uk string) error {
	if strings.TrimSpace(id) == "" || strings.TrimSpace(address) == "" ||
		strings.TrimSpace(street) == "" || strings.TrimSpace(house) == "" || strings.TrimSpace(uk) == "" {
		return errors.New("не заполнены обязательные поля чата")
	}
	return nil
}

func appendImportError(rowErrors []importRowError, row int, message string) []importRowError {
	if len(rowErrors) < maxImportErrors {
		return append(rowErrors, importRowError{Row: row, Error: message})
	}
	return rowErrors
}

func exceedsImportRowLimit(rowNum int) bool {
	return rowNum > maxImportRows+1 // заголовок не входит в лимит строк данных
}

func ImportExcel(w http.ResponseWriter, r *http.Request) {
	// Ограничиваем размер загружаемого файла
	r.Body = http.MaxBytesReader(w, r.Body, maxUploadBytes)

	if err := r.ParseMultipartForm(32 << 20); err != nil {
		slog.Warn("failed to parse import form", "error", err)
		util.WriteJSON(w, map[string]any{"success": false, "error": "некорректная форма загрузки"}, http.StatusBadRequest)
		return
	}

	file, header, err := r.FormFile("file")
	if err != nil {
		util.WriteJSON(w, map[string]any{"success": false, "error": "поле file обязательно"}, http.StatusBadRequest)
		return
	}
	defer file.Close()

	f, err := openImportWorkbook(file, 0)
	if err != nil {
		slog.Warn("failed to open excel file", "error", err)
		util.WriteJSON(w, map[string]any{"success": false, "error": "не удалось прочитать Excel-файл"}, http.StatusBadRequest)
		return
	}
	defer f.Close()

	sheet := f.GetSheetName(0)
	rows, err := f.Rows(sheet)
	if err != nil {
		slog.Error("failed to read excel rows", "error", err)
		util.WriteJSON(w, map[string]any{"success": false, "error": "ошибка чтения Excel-файла"}, http.StatusInternalServerError)
		return
	}
	defer rows.Close()

	records, rowErrors, err := readImportRows(rows)
	if len(rowErrors) > 0 {
		// Ничего не пишем, пока в файле есть ошибки: импорт атомарен.
		util.WriteJSON(w, map[string]any{
			"success": false,
			"error":   "импорт отменён: в файле есть ошибки",
			"errors":  rowErrors,
			"rows":    0,
		}, http.StatusBadRequest)
		return
	}
	if err != nil {
		slog.Error("failed to parse import rows", "error", err)
		util.WriteJSON(w, map[string]any{"success": false, "error": "ошибка чтения Excel-файла"}, http.StatusInternalServerError)
		return
	}

	// Запись выполняется только при явном confirm=true. Любое другое
	// значение, включая отсутствие параметра, — предпросмотр без записи.
	confirmed := false
	if raw := strings.TrimSpace(firstValue(r.Form["confirm"])); raw != "" {
		if parsed, parseErr := strconv.ParseBool(raw); parseErr == nil {
			confirmed = parsed
		}
	}
	if !confirmed {
		added, updated, err := countImportRows(records)
		if err != nil {
			slog.Error("failed to preview imported rows", "error", err)
			util.WriteJSON(w, map[string]any{"success": false, "error": "ошибка проверки данных"}, http.StatusInternalServerError)
			return
		}
		util.WriteJSON(w, map[string]any{
			"success": true,
			"preview": true,
			"rows":    len(records),
			"added":   added,
			"updated": updated,
			"file":    header.Filename,
		}, http.StatusOK)
		return
	}

	added, updated, err := saveImportRows(records)
	if err != nil {
		slog.Error("failed to save imported rows", "error", err)
		util.WriteJSON(w, map[string]any{"success": false, "error": "ошибка сохранения данных"}, http.StatusInternalServerError)
		return
	}

	util.WriteJSON(w, map[string]any{
		"success": true,
		"rows":    len(records),
		"added":   added,
		"updated": updated,
		"file":    header.Filename,
	}, http.StatusOK)
}

// importHeaderColumns — обязательные колонки файла импорта.
var importHeaderColumns = []string{"id", "address", "street", "house", "uk"}

// validateImportHeader проверяет первую строку файла: колонки должны идти
// в ожидаемом порядке. Регистр и пробелы по краям не важны.
func validateImportHeader(cols []string) error {
	if len(cols) < len(importHeaderColumns) {
		return fmt.Errorf("неверный заголовок: ожидается %s", strings.Join(importHeaderColumns, ", "))
	}
	for i, want := range importHeaderColumns {
		if !strings.EqualFold(strings.TrimSpace(cols[i]), want) {
			return fmt.Errorf("неверный заголовок: ожидается %s", strings.Join(importHeaderColumns, ", "))
		}
	}
	return nil
}

// readImportRows читает и валидирует все строки, не обращаясь к БД.
// Содержимое строк не логируется.
func readImportRows(rows *excelize.Rows) ([]importRow, []importRowError, error) {
	var (
		records   []importRow
		rowErrors []importRowError
		seen      = make(map[string]int)
		rowNum    int
	)

	for rows.Next() {
		cols, err := rows.Columns()
		if err != nil {
			return nil, nil, err
		}

		rowNum++
		if exceedsImportRowLimit(rowNum) {
			rowErrors = appendImportError(rowErrors, rowNum, fmt.Sprintf("превышен лимит в %d строк данных", maxImportRows))
			return records, rowErrors, nil
		}
		if rowNum == 1 { // заголовок
			if err := validateImportHeader(cols); err != nil {
				rowErrors = appendImportError(rowErrors, 1, err.Error())
				return nil, rowErrors, err
			}
			continue
		}
		if isEmptyRow(cols) { // пустой хвост Excel
			continue
		}
		if len(cols) < 5 {
			rowErrors = appendImportError(rowErrors, rowNum, fmt.Sprintf("нужно 5 колонок, найдено %d", len(cols)))
			continue
		}

		id, err := database.NormalizeChatID(cols[0])
		if err != nil {
			rowErrors = appendImportError(rowErrors, rowNum, err.Error())
			continue
		}
		address, street := strings.TrimSpace(cols[1]), strings.TrimSpace(cols[2])
		house, uk := strings.TrimSpace(cols[3]), strings.TrimSpace(cols[4])
		if err := validateChatFields(id, address, street, house, uk); err != nil {
			rowErrors = appendImportError(rowErrors, rowNum, err.Error())
			continue
		}
		if first, ok := seen[id]; ok {
			rowErrors = appendImportError(rowErrors, rowNum, fmt.Sprintf("дубликат ID (впервые встречается в строке %d)", first))
			continue
		}
		seen[id] = rowNum

		records = append(records, importRow{
			id:      id,
			address: address,
			street:  street,
			house:   house,
			uk:      uk,
		})
	}
	if err := rows.Error(); err != nil {
		return nil, nil, err
	}
	return records, rowErrors, nil
}

// saveImportRows пишет проверенные строки одной транзакцией и считает,
// сколько чатов добавлено, а сколько обновлено.
func saveImportRows(records []importRow) (added, updated int, err error) {
	db := database.GetDB()
	if db == nil || db.DB == nil {
		return 0, 0, errors.New("соединение с БД не инициализировано")
	}

	tx, err := db.Begin()
	if err != nil {
		return 0, 0, err
	}
	defer func() { _ = tx.Rollback() }()

	const upsertSQL = `INSERT INTO chats(id, address, street, house, uk)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			address = excluded.address,
			street  = excluded.street,
			house   = excluded.house,
			uk      = excluded.uk`

	for _, record := range records {
		var exists int
		err := tx.QueryRow(`SELECT 1 FROM chats WHERE id = ?`, record.id).Scan(&exists)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			added++
		case err != nil:
			return 0, 0, err
		default:
			updated++
		}

		if _, err := tx.Exec(upsertSQL,
			record.id, record.address, record.street, record.house, record.uk); err != nil {
			return 0, 0, err
		}
	}

	if err := tx.Commit(); err != nil {
		return 0, 0, err
	}
	return added, updated, nil
}

// countImportRows считает added/updated без записи: используется для
// предпросмотра, чтобы пользователь подтвердил импорт до изменения БД.
func countImportRows(records []importRow) (added, updated int, err error) {
	db := database.GetDB()
	if db == nil || db.DB == nil {
		return 0, 0, errors.New("соединение с БД не инициализировано")
	}
	for _, record := range records {
		var exists int
		err := db.QueryRow(`SELECT 1 FROM chats WHERE id = ?`, record.id).Scan(&exists)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			added++
		case err != nil:
			return 0, 0, err
		default:
			updated++
		}
	}
	return added, updated, nil
}

// firstValue возвращает первое значение параметра формы или пустую строку.
func firstValue(values []string) string {
	if len(values) == 0 {
		return ""
	}
	return values[0]
}

func isEmptyRow(cols []string) bool {
	for _, c := range cols {
		if strings.TrimSpace(c) != "" {
			return false
		}
	}
	return true
}
