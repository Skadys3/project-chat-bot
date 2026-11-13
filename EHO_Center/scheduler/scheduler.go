package scheduler

import (
	"encoding/json"
	"log/slog"
	"sync"
	"time"

	database "EHO_Center/database_module"
	"EHO_Center/handlers"
)

type scheduledPayload struct {
	Text   string   `json:"text"`
	ChatID []string `json:"chatid"`
	Names  []string `json:"names"`
	Sizes  []int64  `json:"sizes"`
	Types  []string `json:"types"`
	Tokens []string `json:"tokens"`
	Delay  int      `json:"delay"`
}

func Start(interval time.Duration, concurrency int) {
	if interval <= 0 {
		interval = 30 * time.Second
	}
	if concurrency < 1 {
		concurrency = 1
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	slog.Info("scheduled-message worker started", "interval", interval, "concurrency", concurrency)
	for range ticker.C {
		processDue(concurrency)
	}
}

func processDue(concurrency int) {
	tasks, err := database.GetDueScheduledMessages()
	if err != nil {
		slog.Error("failed to fetch due scheduled messages", "error", err)
		return
	}
	if len(tasks) == 0 {
		return
	}

	semaphore := make(chan struct{}, concurrency)
	var workers sync.WaitGroup
	for _, task := range tasks {
		semaphore <- struct{}{}
		if err := database.MarkScheduledStatus(task.ID, "sending"); err != nil {
			slog.Error("failed to mark scheduled message as sending", "error", err)
			<-semaphore
			continue
		}
		workers.Add(1)
		go func() {
			defer workers.Done()
			defer func() { <-semaphore }()
			processTask(task)
		}()
	}
	workers.Wait()
}

func processTask(task database.ScheduledMessage) {
	var payload scheduledPayload
	if err := json.Unmarshal([]byte(task.Payload), &payload); err != nil {
		slog.Warn("scheduled message payload is invalid", "error", err)
		_ = database.MarkScheduledStatus(task.ID, "error")
		return
	}

	slog.Info("processing scheduled message", "recipient_count", len(payload.ChatID))
	response, _ := handlers.SendBroadcast(task.UserID, payload.Text, payload.ChatID, payload.Names, payload.Sizes, payload.Types, payload.Tokens, "schedule", payload.Delay)
	if success, _ := response["success"].(bool); success {
		_ = database.MarkScheduledStatus(task.ID, "sent")
		slog.Info("scheduled message completed")
		return
	}
	_ = database.MarkScheduledStatus(task.ID, "error")
	slog.Error("scheduled message delivery failed")
}
