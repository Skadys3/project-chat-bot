// Package queue — фоновая очередь рассылок.
//
// Задание и результаты по каждому чату хранятся в БД, поэтому отмена,
// повтор только неуспешных адресатов и восстановление после рестарта
// не зависят от памяти процесса. Прогресс публикуется через SSE-брокер.
package queue

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	database "eho-center/database_module"
	"eho-center/internal/maxapi"
	"eho-center/progress"
)

const (
	tempStorageTTL = 7 * 24 * time.Hour
	cleanupPeriod  = 6 * time.Hour
)

// Attachment — готовое к отправке вложение (токен уже получен).
type Attachment struct {
	Type  string `json:"type"`
	Token string `json:"token"`
}

// Message — задание рассылки, сохраняемое в broadcasts.payload.
type Message struct {
	Text        string       `json:"text"`
	ChatIDs     []string     `json:"chatid,omitempty"`
	Names       []string     `json:"names,omitempty"`
	Sizes       []int64      `json:"sizes,omitempty"`
	Types       []string     `json:"types,omitempty"`
	Attachments []Attachment `json:"attachments,omitempty"`
	Delay       int          `json:"delay,omitempty"`
}

// Manager выполняет задания в пуле воркеров.
type Manager struct {
	client      *maxapi.Client
	concurrency int

	ctx    context.Context
	cancel context.CancelFunc

	mu     sync.Mutex
	active map[int64]context.CancelFunc
	wg     sync.WaitGroup
}

// New создаёт менеджер очереди. ctx управляет жизнью всех воркеров.
func New(ctx context.Context, client *maxapi.Client, concurrency int) *Manager {
	if concurrency < 1 {
		concurrency = 1
	}
	managerCtx, cancel := context.WithCancel(ctx)
	return &Manager{
		client:      client,
		concurrency: concurrency,
		ctx:         managerCtx,
		cancel:      cancel,
		active:      make(map[int64]context.CancelFunc),
	}
}

// Start восстанавливает зависшие задания и запускает периодическую очистку.
func (m *Manager) Start() {
	recovered, err := database.RecoverRunningBroadcasts(time.Now().UTC())
	if err != nil {
		slog.Error("failed to recover stuck broadcasts", "error", err)
	}
	for _, id := range recovered {
		slog.Info("recovering stuck broadcast", "broadcast_id", id)
		m.Enqueue(id)
	}

	pending, err := database.GetPendingBroadcasts()
	if err != nil {
		slog.Error("failed to list pending broadcasts", "error", err)
	}
	for _, id := range pending {
		slog.Info("resuming pending broadcast", "broadcast_id", id)
		m.Enqueue(id)
	}

	m.cleanupTempStorage()
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		ticker := time.NewTicker(cleanupPeriod)
		defer ticker.Stop()
		for {
			select {
			case <-m.ctx.Done():
				return
			case <-ticker.C:
				m.cleanupTempStorage()
			}
		}
	}()
}

func (m *Manager) cleanupTempStorage() {
	removed, err := database.CleanOldTempFiles(time.Now().UTC().Add(-tempStorageTTL))
	if err != nil {
		slog.Error("failed to clean temporary storage", "error", err)
		return
	}
	if removed > 0 {
		slog.Info("expired temporary uploads removed", "count", removed)
	}
}

// Create сохраняет задание, ставит его в очередь и возвращает id.
func (m *Manager) Create(userID int64, kind string, message Message, scheduledID int64) (int64, error) {
	if m == nil {
		return 0, errors.New("queue: manager is not configured")
	}
	payload, err := json.Marshal(message)
	if err != nil {
		return 0, fmt.Errorf("encode broadcast payload: %w", err)
	}
	id, err := database.CreateBroadcast(userID, kind, string(payload), message.ChatIDs, scheduledID)
	if err != nil {
		return 0, err
	}
	if scheduledID != 0 {
		if err := database.SetScheduledBroadcast(scheduledID, id); err != nil {
			slog.Warn("failed to link scheduled message to broadcast", "error", err)
		}
	}

	progress.Default.Publish(userID, progress.Event{
		Type:    "progress",
		Task:    taskName(kind),
		ID:      id,
		Current: 0,
		Total:   len(message.ChatIDs),
		Message: "Рассылка поставлена в очередь",
	})

	m.Enqueue(id)
	return id, nil
}

// Enqueue запускает обработку задания, если оно ещё не выполняется.
func (m *Manager) Enqueue(id int64) {
	if m == nil {
		return
	}
	m.mu.Lock()
	if _, exists := m.active[id]; exists {
		m.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(m.ctx)
	m.active[id] = cancel
	m.mu.Unlock()

	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		defer func() {
			m.mu.Lock()
			delete(m.active, id)
			m.mu.Unlock()
			cancel()
		}()
		m.run(ctx, id)
	}()
}

// Cancel просит активное задание остановиться. Если задание ещё не
// запущено, публикует итоговое событие, чтобы UI закрыл прогресс.
func (m *Manager) Cancel(id int64) {
	if m == nil {
		return
	}
	m.mu.Lock()
	cancel := m.active[id]
	m.mu.Unlock()
	if cancel != nil {
		cancel()
		return
	}
	if broadcast, err := database.GetBroadcast(id); err == nil {
		progress.Default.Publish(broadcast.UserID, progress.Event{
			Type:    "done",
			Task:    taskName(broadcast.Kind),
			ID:      id,
			Current: broadcast.Total,
			Total:   broadcast.Total,
			Status:  "cancelled",
			Message: "Рассылка отменена",
		})
	}
}

// Shutdown останавливает воркеры и ждёт их завершения.
func (m *Manager) Shutdown(ctx context.Context) error {
	if m == nil {
		return nil
	}
	m.cancel()

	done := make(chan struct{})
	go func() {
		m.wg.Wait()
		close(done)
	}()

	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (m *Manager) run(ctx context.Context, id int64) {
	started, err := database.MarkBroadcastRunning(id)
	if err != nil {
		slog.Error("failed to mark broadcast running", "broadcast_id", id, "error", err)
		return
	}
	if !started {
		return
	}

	broadcast, err := database.GetBroadcast(id)
	if err != nil {
		slog.Error("failed to load broadcast", "broadcast_id", id, "error", err)
		return
	}

	var message Message
	if err := json.Unmarshal([]byte(broadcast.Payload), &message); err != nil {
		slog.Error("invalid broadcast payload", "broadcast_id", id, "error", err)
		_ = database.FinalizeBroadcast(id, "failed")
		return
	}

	targets, err := database.GetPendingTargets(id)
	if err != nil {
		slog.Error("failed to load broadcast targets", "broadcast_id", id, "error", err)
		return
	}
	if len(targets) == 0 {
		m.finalize(broadcast)
		return
	}

	type jobResult struct {
		target database.BroadcastTarget
		mid    string
		err    error
	}

	jobs := make(chan database.BroadcastTarget)
	results := make(chan jobResult, len(targets))

	workers := m.concurrency
	if workers > len(targets) {
		workers = len(targets)
	}
	var workersWG sync.WaitGroup
	for i := 0; i < workers; i++ {
		workersWG.Add(1)
		go func() {
			defer workersWG.Done()
			for target := range jobs {
				if ctx.Err() != nil {
					return
				}
				// Фиксируем начало отправки до запроса: если процесс
				// упадёт, при старте цель не будет отправлена повторно.
				if err := database.MarkBroadcastTargetSending(target.ID); err != nil {
					slog.Error("failed to mark target sending", "target_id", target.ID, "error", err)
				}
				mid, sendErr := m.send(ctx, message, target.ChatID)
				results <- jobResult{target: target, mid: mid, err: sendErr}
				if message.Delay > 0 {
					timer := time.NewTimer(time.Duration(message.Delay) * time.Millisecond)
					select {
					case <-timer.C:
					case <-ctx.Done():
						timer.Stop()
						return
					}
				}
			}
		}()
	}

	go func() {
		defer close(jobs)
		for _, target := range targets {
			select {
			case jobs <- target:
			case <-ctx.Done():
				return
			}
		}
	}()
	go func() {
		workersWG.Wait()
		close(results)
	}()

	done := 0
	total := len(targets)
	failedCount := 0
	for result := range results {
		attempts := result.target.Attempts + 1
		if result.err != nil {
			updateTarget(func() error {
				return database.UpdateBroadcastTarget(result.target.ID, "error", "", truncateError(result.err.Error()), attempts)
			})
			failedCount++
		} else {
			updateTarget(func() error {
				return database.UpdateBroadcastTarget(result.target.ID, "sent", result.mid, "", attempts)
			})
		}
		done++

		progress.Default.Publish(broadcast.UserID, progress.Event{
			Type:    "progress",
			Task:    taskName(broadcast.Kind),
			ID:      id,
			Current: done,
			Total:   total,
			Failed:  failedCount,
			Message: fmt.Sprintf("Отправка: %d из %d", done, total),
		})
	}

	if ctx.Err() != nil {
		// Задание остановлено или сервис завершается. Сохраняем историю по
		// уже отправленным целям из БД, иначе mid останутся только в памяти.
		m.saveHistory(broadcast)
		current, err := database.GetBroadcast(id)
		if err == nil && current.Status == "cancelled" {
			progress.Default.Publish(broadcast.UserID, progress.Event{
				Type: "done", Task: taskName(broadcast.Kind), ID: id,
				Current: done, Total: total,
				Status: "cancelled", Message: "Рассылка отменена",
			})
		}
		return
	}

	m.finalize(broadcast)
}

func (m *Manager) send(ctx context.Context, message Message, chatID string) (string, error) {
	payload := map[string]any{
		"text":   message.Text,
		"format": "markdown",
	}
	if len(message.Attachments) > 0 {
		attachments := make([]map[string]any, 0, len(message.Attachments))
		for _, attachment := range message.Attachments {
			attachments = append(attachments, map[string]any{
				"type": attachment.Type,
				"payload": map[string]any{
					"token": attachment.Token,
				},
			})
		}
		payload["attachments"] = attachments
	}
	return m.client.SendMessage(ctx, chatID, payload)
}

func (m *Manager) finalize(broadcast *database.Broadcast) {
	targets, err := database.GetBroadcastTargets(broadcast.ID)
	if err != nil {
		slog.Error("failed to count broadcast targets", "broadcast_id", broadcast.ID, "error", err)
		return
	}

	var sent, failed, cancelled int
	for _, target := range targets {
		switch target.Status {
		case "sent":
			sent++
		case "error":
			failed++
		case "cancelled":
			cancelled++
		}
	}

	status := "completed"
	switch {
	case cancelled > 0 && failed == 0:
		status = "cancelled"
	case failed > 0 && sent > 0:
		status = "partial"
	case failed > 0:
		status = "failed"
	}

	m.saveHistory(broadcast)

	if err := database.FinalizeBroadcast(broadcast.ID, status); err != nil {
		slog.Error("failed to finalize broadcast", "broadcast_id", broadcast.ID, "error", err)
	}
	if broadcast.ScheduledID != 0 {
		scheduledStatus := "sent"
		if status != "completed" {
			scheduledStatus = "error"
		}
		if err := database.MarkScheduledStatus(broadcast.ScheduledID, scheduledStatus); err != nil {
			slog.Error("failed to update scheduled message status", "scheduled_id", broadcast.ScheduledID, "error", err)
		}
	}

	eventType := "done"
	message := "Все сообщения отправлены"
	switch status {
	case "partial":
		eventType = "error"
		message = fmt.Sprintf("%d сообщений не отправлено", failed)
	case "failed":
		eventType = "error"
		message = "Сообщения не отправлены"
	case "cancelled":
		eventType = "done"
		message = "Рассылка отменена"
	}

	progress.Default.Publish(broadcast.UserID, progress.Event{
		Type:    eventType,
		Task:    taskName(broadcast.Kind),
		ID:      broadcast.ID,
		Current: len(targets),
		Total:   len(targets),
		Failed:  failed,
		Status:  status,
		Message: message,
	})

	slog.Info("broadcast finished", "broadcast_id", broadcast.ID, "status", status, "sent", sent, "failed", failed)
}

// saveHistory сохраняет историю рассылки. mid берутся из broadcast_targets,
// а не из памяти: задание может быть отменено или прервано остановкой
// сервиса, и тогда часть сообщений уже отправлена. Повторная запись
// безопасна: mid уникальны в пределах unic_id (миграция 0006).
func (m *Manager) saveHistory(broadcast *database.Broadcast) {
	mids, err := database.GetSentTargetMids(broadcast.ID)
	if err != nil {
		slog.Error("failed to load sent mids", "broadcast_id", broadcast.ID, "error", err)
		return
	}
	if len(mids) == 0 {
		return
	}

	var message Message
	if err := json.Unmarshal([]byte(broadcast.Payload), &message); err != nil {
		return
	}

	tokens := make([]string, 0, len(message.Attachments))
	types := make([]string, 0, len(message.Attachments))
	for _, attachment := range message.Attachments {
		tokens = append(tokens, attachment.Token)
		types = append(types, attachment.Type)
	}

	names := message.Names
	sizes := message.Sizes
	if len(names) != len(tokens) || len(sizes) != len(tokens) {
		names = nil
		sizes = nil
	}
	if len(message.Types) == len(tokens) {
		types = message.Types
	}
	attFlag := 0
	if len(tokens) > 0 {
		attFlag = 1
	}

	if broadcast.HistoryID == 0 {
		unicID, err := database.AddNewMessagesInf(mids, message.Text, names, sizes, tokens, types, attFlag)
		if err != nil {
			slog.Error("failed to save broadcast history", "broadcast_id", broadcast.ID, "error", err)
			return
		}
		if err := database.SetBroadcastHistory(broadcast.ID, unicID); err != nil {
			slog.Warn("failed to link broadcast history", "broadcast_id", broadcast.ID, "error", err)
		}
		return
	}

	if err := database.AppendMidsToUnic(broadcast.HistoryID, mids); err != nil {
		slog.Error("failed to append broadcast history", "broadcast_id", broadcast.ID, "error", err)
	}
}

func taskName(kind string) string {
	if kind == "schedule" {
		return "schedule"
	}
	return "send"
}

func truncateError(value string) string {
	if len(value) > 500 {
		return value[:500]
	}
	return value
}

// updateTarget записывает статус адресата и повторяет попытку один раз.
// Ошибка записи иначе потеряла бы статус цели: при рестарте она снова
// считалась бы отправляемой, а прогресс разошёлся бы с БД.
func updateTarget(update func() error) {
	err := update()
	if err == nil {
		return
	}
	slog.Error("failed to update broadcast target, retrying", "error", err)
	if retryErr := update(); retryErr != nil {
		slog.Error("failed to update broadcast target after retry", "error", retryErr)
	}
}
