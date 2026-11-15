// handlers/import.go
package handlers

import (
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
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
)

// openImportWorkbook открывает xlsx с ограничениями распаковки.
func openImportWorkbook(r io.Reader, unzipLimit int64) (*excelize.File, error) {
	if unzipLimit <= 0 {
		unzipLimit = maxImportUnzipBytes
	}
	return excelize.OpenReader(r, excelize.Options{
		UnzipSizeLimit:    unzipLimit,
		UnzipXMLSizeLimit: min(unzipLimit, int64(maxImportXMLBytes)),
	})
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

func ImportExcel(w http.ResponseWriter, r *http.Request) {
	// Ограничиваем размер загружаемого файла
	r.Body = http.MaxBytesReader(w, r.Body, maxUploadBytes)

	if err := r.ParseMultipartForm(32 << 20); err != nil {
		slog.Warn("failed to parse import form", "error", err)
		util.WriteJSON(w, "некорректная форма загрузки", http.StatusBadRequest)
		return
	}

	file, header, err := r.FormFile("file")
	if err != nil {
		util.WriteJSON(w, "поле file обязательно", http.StatusBadRequest)
		return
	}
	defer file.Close()

	f, err := openImportWorkbook(file, 0)
	if err != nil {
		slog.Warn("failed to open excel file", "error", err)
		util.WriteJSON(w, "не удалось прочитать Excel-файл", http.StatusBadRequest)
		return
	}
	defer f.Close()

	sheet := f.GetSheetName(0)
	rows, err := f.Rows(sheet)
	if err != nil {
		slog.Error("failed to read excel rows", "error", err)
		util.WriteJSON(w, "ошибка чтения Excel-файла", http.StatusInternalServerError)
		return
	}
	defer rows.Close()

	records, rowErrors, err := readImportRows(rows)
	if err != nil {
		slog.Error("failed to parse import rows", "error", err)
		util.WriteJSON(w, "ошибка чтения Excel-файла", http.StatusInternalServerError)
		return
	}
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

	added, updated, err := saveImportRows(records)
	if err != nil {
		slog.Error("failed to save imported rows", "error", err)
		util.WriteJSON(w, "ошибка сохранения данных", http.StatusInternalServerError)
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
		if rowNum == 1 { // заголовок
			continue
		}
		if isEmptyRow(cols) { // пустой хвост Excel
			continue
		}
		if len(cols) < 5 {
			rowErrors = append(rowErrors, importRowError{
				Row:   rowNum,
				Error: fmt.Sprintf("нужно 5 колонок, найдено %d", len(cols)),
			})
			continue
		}

		id, err := database.NormalizeChatID(cols[0])
		if err != nil {
			rowErrors = append(rowErrors, importRowError{Row: rowNum, Error: err.Error()})
			continue
		}
		if first, ok := seen[id]; ok {
			rowErrors = append(rowErrors, importRowError{
				Row:   rowNum,
				Error: fmt.Sprintf("дубликат ID (впервые встречается в строке %d)", first),
			})
			continue
		}
		seen[id] = rowNum

		records = append(records, importRow{
			id:      id,
			address: strings.TrimSpace(cols[1]),
			street:  strings.TrimSpace(cols[2]),
			house:   strings.TrimSpace(cols[3]),
			uk:      strings.TrimSpace(cols[4]),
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

func isEmptyRow(cols []string) bool {
	for _, c := range cols {
		if strings.TrimSpace(c) != "" {
			return false
		}
	}
	return true
}
