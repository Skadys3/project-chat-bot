// handlers/import.go
package handlers

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"

	database "EHO_Center/database_module"
	"EHO_Center/util"

	"github.com/xuri/excelize/v2"
	"log/slog"
)

func ImportExcel(w http.ResponseWriter, r *http.Request) {
	// Ограничиваем размер загружаемого файла
	r.Body = http.MaxBytesReader(w, r.Body, maxUploadBytes)

	if err := r.ParseMultipartForm(32 << 20); err != nil {
		util.WriteJSON(w, "ошибка разбора формы: "+err.Error(), http.StatusBadRequest)
		return
	}

	file, header, err := r.FormFile("file")
	if err != nil {
		util.WriteJSON(w, "поле file обязательно", http.StatusBadRequest)
		return
	}
	defer file.Close()

	// excelize.OpenReader читает xlsx из потока
	f, err := excelize.OpenReader(file)
	if err != nil {
		util.WriteJSON(w, "не удалось открыть Excel: "+err.Error(), http.StatusBadRequest)
		return
	}
	defer f.Close()

	sheet := f.GetSheetName(0) // первый лист
	rows, err := f.Rows(sheet) // потоковый итератор
	if err != nil {
		util.WriteJSON(w, err.Error(), http.StatusInternalServerError)
		return
	}
	defer rows.Close()

	// Транзакция: либо все строки, либо ни одной
	tx, err := database.GetDB().Begin()
	if err != nil {
		util.WriteJSON(w, err.Error(), http.StatusInternalServerError)
		return
	}
	defer tx.Rollback()

	const insertSQL = `INSERT OR REPLACE INTO chats(id, address, street, house, uk)
	                   VALUES (?, ?, ?, ?, ?)`

	rowNum := 0
	importCount := 0
	for rows.Next() {
		cols, err := rows.Columns()
		if err != nil {
			util.WriteJSON(w, err.Error(), http.StatusInternalServerError)
			return
		}

		rowNum++
		slog.Debug("legacy diagnostic suppressed to protect sensitive data")

		// 1. Пропускаем заголовок
		if rowNum == 1 {
			continue
		}
		// 2. Пропускаем полностью пустые строки (частый хвост Excel)
		if isEmptyRow(cols) {
			continue
		}
		// 3. Теперь проверяем количество колонок
		if len(cols) < 5 {
			util.WriteJSON(w,
				fmt.Sprintf("строка %d: нужно 5 колонок, найдено %d", rowNum, len(cols)),
				http.StatusBadRequest)
			return
		}

		importCount++

		_, err = tx.Exec(insertSQL,
			strings.TrimSpace(cols[0]),
			strings.TrimSpace(cols[1]),
			strings.TrimSpace(cols[2]),
			strings.TrimSpace(cols[3]),
			strings.TrimSpace(cols[4]),
		)
		if err != nil {
			util.WriteJSON(w,
				"строка "+itoa(rowNum)+": "+err.Error(),
				http.StatusInternalServerError)
			return
		}
	}
	if err := rows.Error(); err != nil {
		util.WriteJSON(w, err.Error(), http.StatusInternalServerError)
		return
	}

	if err := tx.Commit(); err != nil {
		util.WriteJSON(w, err.Error(), http.StatusInternalServerError)
		return
	}

	util.WriteJSON(w, map[string]any{
		"success": true,
		"rows":    importCount,
		"file":    header.Filename,
	}, http.StatusOK)
}

func itoa(n int) string { return strconv.Itoa(n) }

func isEmptyRow(cols []string) bool {
	for _, c := range cols {
		if strings.TrimSpace(c) != "" {
			return false
		}
	}
	return true
}
