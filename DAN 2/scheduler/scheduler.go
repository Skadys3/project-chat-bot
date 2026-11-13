// Package scheduler — фоновый воркер отложенной отправки.
//
// Раз в 30 секунд проверяет таблицу scheduled_messages на «созревшие»
// задачи (status='pending' и scheduled_at <= now) и выполняет их через
// общую функцию handlers.SendBroadcast.
package scheduler

import (
	"encoding/json"
	"log"
	"time"

	database "EHO_Center/database_module"
	"EHO_Center/handlers"
)

// Start запускает бесконечный цикл воркера. Вызывать из main() в отдельной горутине.
func Start() {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()

	log.Println("scheduler: воркер запущен (проверка каждые 30 сек)")

	for range ticker.C {
		processDue()
	}
}

// scheduledPayload — то, что мы храним в scheduled_messages.payload.
type scheduledPayload struct {
	Text   string   `json:"text"`
	ChatID []string `json:"chatid"`
	Names  []string `json:"names"`
	Sizes  []int64  `json:"sizes"`
	Types  []string `json:"types"`
	Tokens []string `json:"tokens"`
	Delay  int      `json:"delay"`
}

func processDue() {
	tasks, err := database.GetDueScheduledMessages()
	if err != nil {
		log.Printf("scheduler: ошибка получения задач: %v", err)
		return
	}
	if len(tasks) == 0 {
		return
	}

	log.Printf("scheduler: найдено %d задач(и) к отправке", len(tasks))

	for _, t := range tasks {
		// Помечаем 'sending' сразу, чтобы избежать повторной отправки
		// при перезапуске/долгой обработке.
		if err := database.MarkScheduledStatus(t.ID, "sending"); err != nil {
			log.Printf("scheduler: не удалось пометить id=%d как sending: %v", t.ID, err)
			continue
		}

		var p scheduledPayload
		if err := json.Unmarshal([]byte(t.Payload), &p); err != nil {
			log.Printf("scheduler: битый payload id=%d: %v", t.ID, err)
			_ = database.MarkScheduledStatus(t.ID, "error")
			continue
		}

		log.Printf("scheduler: отправка id=%d на %d чатов (запланировано на %s)",
			t.ID, len(p.ChatID), t.ScheduledAt)

		resp, _ := handlers.SendBroadcast(t.UserID, p.Text, p.ChatID, p.Names, p.Sizes, p.Types, p.Tokens, "schedule", p.Delay)

		if ok, _ := resp["success"].(bool); ok {
			_ = database.MarkScheduledStatus(t.ID, "sent")
			log.Printf("scheduler: id=%d успешно отправлено", t.ID)
		} else {
			_ = database.MarkScheduledStatus(t.ID, "error")
			log.Printf("scheduler: id=%d ошибка отправки: %v", t.ID, resp["error"])
		}
	}
}
