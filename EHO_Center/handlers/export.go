// handlers/export.go
package handlers

import (
	"net/http"
	"time"

	database "EHO_Center/database_module"
	"EHO_Center/util"

	"github.com/xuri/excelize/v2"
)

func ExportExcel(w http.ResponseWriter, r *http.Request) {
	table := r.URL.Query().Get("table")
	if table == "" {
		util.WriteJSON(w, "параметр table обязателен", http.StatusBadRequest)
		return
	}

	// Заголовки для скачивания файла
	filename := table + "_" + time.Now().Format("20060102_150405") + ".xlsx"
	w.Header().Set("Content-Type",
		"application/vnd.openxmlformats-officedocument.spreadsheetml.sheet")
	w.Header().Set("Content-Disposition", `attachment; filename="`+filename+`"`)

	// Создаём Excel и потоковый писатель (экономит память)
	f := excelize.NewFile()
	defer f.Close()

	sw, err := f.NewStreamWriter("Sheet1")
	if err != nil {
		util.WriteJSON(w, err.Error(), http.StatusInternalServerError)
		return
	}

	// Заголовки столбцов
	headers := []interface{}{"id", "address", "street", "house", "uk"}
	if err := sw.SetRow("A1", headers); err != nil {
		util.WriteJSON(w, err.Error(), http.StatusInternalServerError)
		return
	}

	// Читаем данные из БД и пишем построчно
	rows, err := database.GetDB().Query(
		`SELECT id, address, street, house, uk FROM chats`)
	if err != nil {
		util.WriteJSON(w, err.Error(), http.StatusInternalServerError)
		return
	}
	defer rows.Close()

	rowIdx := 2
	for rows.Next() {
		var id, address, street, house, uk string
		if err := rows.Scan(&id, &address, &street, &house, &uk); err != nil {
			util.WriteJSON(w, err.Error(), http.StatusInternalServerError)
			return
		}

		cell, _ := excelize.CoordinatesToCellName(1, rowIdx)
		if err := sw.SetRow(cell, []interface{}{id, address, street, house, uk}); err != nil {
			util.WriteJSON(w, err.Error(), http.StatusInternalServerError)
			return
		}
		rowIdx++

		// Периодический flush, чтобы не копить буфер в памяти
		if rowIdx%1000 == 0 {
			if err := sw.Flush(); err != nil {
				util.WriteJSON(w, err.Error(), http.StatusInternalServerError)
				return
			}
		}
	}
	if err := rows.Err(); err != nil {
		util.WriteJSON(w, err.Error(), http.StatusInternalServerError)
		return
	}

	// Финализируем поток и отдаём файл клиенту
	if err := sw.Flush(); err != nil {
		util.WriteJSON(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if err := f.Write(w); err != nil {
		// тело уже частично отправлено — только лог
		return
	}
}
