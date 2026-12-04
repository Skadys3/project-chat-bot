// Package scheduler запускает отложенные рассылки, когда наступает их время.
//
// Планировщик не отправляет сообщения сам: он атомарно забирает созревшие
// задачи и передаёт их в общую очередь. Все времена хранятся в UTC.
package scheduler

import (
	"context"
	"encoding/json"
	"log/slog"
	"time"

	database "eho-center/database_module"
	"eho-center/internal/queue"
)

const claimPerTick = 100

type scheduledPayload struct {
	Text    string                   `json:"text"`
	ChatID  []string                 `json:"chatid"`
	Uploads []database.NewAttachment `json:"uploads"`
	Names   []string                 `json:"names,omitempty"`
	Sizes   []int64                  `json:"sizes,omitempty"`
	Types   []string                 `json:"types,omitempty"`
	Tokens  []string                 `json:"tokens,omitempty"`
	Delay   int                      `json:"delay"`
}

// Scheduler связывает таблицу scheduled_messages с очередью рассылок.
type Scheduler struct {
	manager  *queue.Manager
	interval time.Duration
}

func New(manager *queue.Manager, interval time.Duration) *Scheduler {
	if interval <= 0 {
		interval = 30 * time.Second
	}
	return &Scheduler{manager: manager, interval: interval}
}

// Start блокируется до отмены ctx.
func (s *Scheduler) Start(ctx context.Context) {
	if s == nil || s.manager == nil {
		slog.Error("scheduler is not configured")
		return
	}

	if recovered, err := database.RecoverScheduledMessages(time.Now().UTC()); err != nil {
		slog.Error("failed to recover stuck scheduled messages", "error", err)
	} else if recovered > 0 {
		slog.Info("recovered stuck scheduled messages", "count", recovered)
	}

	s.processDue(ctx)

	ticker := time.NewTicker(s.interval)
	defer ticker.Stop()
	slog.Info("scheduled-message worker started", "interval", s.interval)

	for {
		select {
		case <-ctx.Done():
			slog.Info("scheduled-message worker stopped")
			return
		case <-ticker.C:
			s.processDue(ctx)
		}
	}
}

func (s *Scheduler) processDue(ctx context.Context) {
	tasks, err := database.ClaimDueScheduledMessages(time.Now().UTC(), claimPerTick)
	if err != nil {
		slog.Error("failed to claim due scheduled messages", "error", err)
		return
	}

	for _, task := range tasks {
		select {
		case <-ctx.Done():
			return
		default:
		}

		var payload scheduledPayload
		if err := json.Unmarshal([]byte(task.Payload), &payload); err != nil {
			slog.Warn("scheduled message payload is invalid", "scheduled_id", task.ID, "error", err)
			_ = database.MarkScheduledStatus(task.ID, "error")
			continue
		}

		uploads := payload.Uploads
		if len(uploads) == 0 {
			uploads = scheduledUploadsFromFields(payload)
		}
		message := queue.Message{
			Text:        payload.Text,
			ChatIDs:     payload.ChatID,
			Names:       uploadNames(uploads),
			Sizes:       uploadSizes(uploads),
			Types:       uploadTypes(uploads),
			Attachments: uploadsToQueueAttachments(uploads),
			Delay:       payload.Delay,
		}

		if _, err := s.manager.Create(task.UserID, "schedule", message, task.ID); err != nil {
			slog.Error("failed to enqueue scheduled message", "scheduled_id", task.ID, "error", err)
			_ = database.MarkScheduledStatus(task.ID, "error")
			continue
		}
		slog.Info("scheduled message enqueued", "scheduled_id", task.ID, "recipient_count", len(payload.ChatID))
	}
}

func scheduledUploadsFromFields(payload scheduledPayload) []database.NewAttachment {
	uploads := make([]database.NewAttachment, 0, len(payload.Tokens))
	for i, token := range payload.Tokens {
		upload := database.NewAttachment{Token: token, Type: "file"}
		if i < len(payload.Names) {
			upload.Name = payload.Names[i]
		}
		if i < len(payload.Sizes) {
			upload.Size = payload.Sizes[i]
		}
		if i < len(payload.Types) && payload.Types[i] != "" {
			upload.Type = payload.Types[i]
		}
		uploads = append(uploads, upload)
	}
	return uploads
}

func uploadNames(uploads []database.NewAttachment) []string {
	values := make([]string, 0, len(uploads))
	for _, upload := range uploads {
		values = append(values, upload.Name)
	}
	return values
}

func uploadSizes(uploads []database.NewAttachment) []int64 {
	values := make([]int64, 0, len(uploads))
	for _, upload := range uploads {
		values = append(values, upload.Size)
	}
	return values
}

func uploadTypes(uploads []database.NewAttachment) []string {
	values := make([]string, 0, len(uploads))
	for _, upload := range uploads {
		values = append(values, upload.Type)
	}
	return values
}

func uploadsToQueueAttachments(uploads []database.NewAttachment) []queue.Attachment {
	attachments := make([]queue.Attachment, 0, len(uploads))
	for _, upload := range uploads {
		attachments = append(attachments, queue.Attachment{Type: upload.Type, Token: upload.Token})
	}
	return attachments
}
