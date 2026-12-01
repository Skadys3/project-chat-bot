// handlers/export.go
package handlers

import (
	"net/http"
	"strings"
	"time"

	database "eho-center-legacy/database_module"
	"eho-center-legacy/util"

	"github.com/xuri/excelize/v2"
)

func ExportExcel(w http.ResponseWriter, r *http.Request) {
	table := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("table")))

	switch table {
	case "chats":
		exportRows(w, table,
			[]interface{}{"id", "address", "street", "house", "uk"},
			`SELECT id, address, street, house, uk FROM chats ORDER BY id`)
	case "messages":
		exportRows(w, table,
			[]interface{}{"unic_id", "text", "date", "attachments"},
			`SELECT m.unic_id,
			        COALESCE(m.text, ''),
			        m.date,
			        COALESCE(group_concat(a.name || ' [' || a.type || ', ' || a.size || ']', '; '), '')
			 FROM unic_messages m
			 LEFT JOIN attachments a ON a.unic_id = m.unic_id
			 GROUP BY m.unic_id, m.text, m.date
			 ORDER BY m.unic_id`)
	default:
		util.WriteJSON(w, map[string]any{
			"error": "параметр table должен быть chats или messages",
		}, http.StatusBadRequest)
	}
}

// exportRows формирует xlsx и отправляет его только после успешной сборки,
// чтобы при ошибке можно было вернуть корректный JSON.
func exportRows(w http.ResponseWriter, table string, headers []interface{}, query string) {
	db := database.GetDB()
	if db == nil || db.DB == nil {
		util.WriteJSON(w, "соединение с БД не инициализировано", http.StatusInternalServerError)
		return
	}

	f := excelize.NewFile()
	defer f.Close()

	sw, err := f.NewStreamWriter("Sheet1")
	if err != nil {
		util.WriteJSON(w, err.Error(), http.StatusInternalServerError)
		return
	}

	if err := sw.SetRow("A1", headers); err != nil {
		util.WriteJSON(w, err.Error(), http.StatusInternalServerError)
		return
	}

	rows, err := db.Query(query)
	if err != nil {
		util.WriteJSON(w, err.Error(), http.StatusInternalServerError)
		return
	}
	defer rows.Close()

	rowIdx := 2
	for rows.Next() {
		values := make([]interface{}, len(headers))
		dest := make([]interface{}, len(headers))
		for i := range values {
			dest[i] = &values[i]
		}
		if err := rows.Scan(dest...); err != nil {
			util.WriteJSON(w, err.Error(), http.StatusInternalServerError)
			return
		}
		for i, value := range values {
			if value == nil {
				values[i] = ""
			}
		}

		cell, err := excelize.CoordinatesToCellName(1, rowIdx)
		if err != nil {
			util.WriteJSON(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if err := sw.SetRow(cell, values); err != nil {
			util.WriteJSON(w, err.Error(), http.StatusInternalServerError)
			return
		}
		rowIdx++

		// Периодический flush, чтобы не копить буфер в памяти.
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
	if err := sw.Flush(); err != nil {
		util.WriteJSON(w, err.Error(), http.StatusInternalServerError)
		return
	}

	filename := table + "_" + time.Now().Format("20060102_150405") + ".xlsx"
	w.Header().Set("Content-Type",
		"application/vnd.openxmlformats-officedocument.spreadsheetml.sheet")
	w.Header().Set("Content-Disposition", `attachment; filename="`+filename+`"`)

	if err := f.Write(w); err != nil {
		// Тело уже частично отправлено — остаётся только прекратить запись.
		return
	}
}
