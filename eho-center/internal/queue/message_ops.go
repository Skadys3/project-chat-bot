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

type EditPayload struct {
	Text    string                   `json:"text"`
	KeepIDs []int64                  `json:"keep_attachment_ids"`
	Uploads []database.NewAttachment `json:"uploads"`
}

// operationDelay — пауза между запросами к MAX API при обработке истории.
// Переменная пакета, чтобы тесты могли её обнулить.
var operationDelay = 700 * time.Millisecond

type OperationManager struct {
	client    *maxapi.Client
	ctx       context.Context
	cancel    context.CancelFunc
	semaphore chan struct{}
	mu        sync.Mutex
	active    map[int64]context.CancelFunc
	wg        sync.WaitGroup
}

func NewOperationManager(ctx context.Context, client *maxapi.Client, concurrency int) *OperationManager {
	if concurrency < 1 {
		concurrency = 1
	}
	opCtx, cancel := context.WithCancel(ctx)
	return &OperationManager{client: client, ctx: opCtx, cancel: cancel, semaphore: make(chan struct{}, concurrency), active: make(map[int64]context.CancelFunc)}
}

func NewOperationManagerWithPool(ctx context.Context, client *maxapi.Client, pool *Manager) *OperationManager {
	if pool == nil {
		return NewOperationManager(ctx, client, 1)
	}
	opCtx, cancel := context.WithCancel(ctx)
	return &OperationManager{client: client, ctx: opCtx, cancel: cancel, semaphore: pool.workerSlots, active: make(map[int64]context.CancelFunc)}
}

func (m *OperationManager) Start() {
	ids, err := database.RecoverMessageOperations()
	if err != nil {
		slog.Error("failed to recover message operations", "error", err)
		return
	}
	for _, id := range ids {
		m.Enqueue(id)
	}
}

func (m *OperationManager) Create(userID int64, kind string, unicID int64, payload any, mids []string) (int64, error) {
	data, err := json.Marshal(payload)
	if err != nil {
		return 0, err
	}
	id, err := database.CreateMessageOperation(userID, kind, unicID, string(data), mids)
	if err != nil {
		return 0, err
	}
	progress.Default.Publish(userID, progress.Event{Type: "progress", Task: kind, ID: id, Current: 0, Total: len(mids), Status: "pending", Message: "Операция поставлена в очередь"})
	m.Enqueue(id)
	return id, nil
}

func (m *OperationManager) Enqueue(id int64) {
	if m == nil {
		return
	}
	m.mu.Lock()
	if _, ok := m.active[id]; ok {
		m.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(m.ctx)
	m.active[id] = cancel
	m.mu.Unlock()
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		defer func() { m.mu.Lock(); delete(m.active, id); m.mu.Unlock(); cancel() }()
		select {
		case m.semaphore <- struct{}{}:
			defer func() { <-m.semaphore }()
		case <-ctx.Done():
			return
		}
		m.run(ctx, id)
	}()
}

func (m *OperationManager) Cancel(id, userID int64) error {
	if err := database.CancelMessageOperation(id, userID); err != nil {
		return err
	}
	op, _, err := database.GetMessageOperation(id, userID)
	if err != nil {
		return err
	}
	m.mu.Lock()
	cancel := m.active[id]
	m.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	progress.Default.Publish(userID, progress.Event{Type: "done", Task: op.Kind, ID: id, Current: op.Current, Total: op.Total, Failed: op.Failed, Status: "cancelled", Message: "Операция отменена"})
	return nil
}

func (m *OperationManager) Retry(id, userID int64) (int, error) {
	n, err := database.RetryMessageOperation(id, userID)
	if err == nil && n > 0 {
		m.mu.Lock()
		_, active := m.active[id]
		m.mu.Unlock()
		if !active {
			m.Enqueue(id)
		} else {
			go m.enqueueWhenIdle(id)
		}
	}
	return n, err
}

func (m *OperationManager) enqueueWhenIdle(id int64) {
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-m.ctx.Done():
			return
		case <-ticker.C:
			m.mu.Lock()
			_, active := m.active[id]
			m.mu.Unlock()
			if !active {
				m.Enqueue(id)
				return
			}
		}
	}
}

func (m *OperationManager) Shutdown(ctx context.Context) error {
	if m == nil {
		return nil
	}
	m.cancel()
	done := make(chan struct{})
	go func() { m.wg.Wait(); close(done) }()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (m *OperationManager) run(parent context.Context, id int64) {
	started, err := database.MarkMessageOperationRunning(id)
	if err != nil || !started {
		if err != nil {
			slog.Error("failed to start message operation", "id", id, "error", err)
		}
		return
	}
	op, _, err := database.GetMessageOperation(id, 0)
	if err != nil {
		op, _, err = database.GetMessageOperationInternal(id)
	}
	if err != nil {
		slog.Error("failed to load message operation", "id", id, "error", err)
		return
	}
	ctx := parent
	targets, err := database.GetPendingMessageOperationTargets(id)
	if err != nil {
		slog.Error("failed to load operation targets", "id", id, "error", err)
		return
	}
	var payload EditPayload
	if op.Kind == "edit" {
		if err = json.Unmarshal([]byte(op.Payload), &payload); err != nil {
			_ = database.FinalizeMessageOperation(id, "failed", "", nil, nil)
			return
		}
	}
	data := map[string]any{"text": payload.Text, "format": "markdown"}
	atts := make([]map[string]any, 0, len(payload.KeepIDs)+len(payload.Uploads))
	if op.Kind == "edit" {
		kept, e := database.GetAttachmentsByIDs(payload.KeepIDs, op.UnicID)
		if e != nil {
			_ = database.FinalizeMessageOperation(id, "failed", "", nil, nil)
			return
		}
		for _, a := range kept {
			atts = append(atts, map[string]any{"type": a.Type, "payload": map[string]any{"token": a.Token}})
		}
		for _, a := range payload.Uploads {
			atts = append(atts, map[string]any{"type": a.Type, "payload": map[string]any{"token": a.Token}})
		}
		data["attachments"] = atts
	}
	for _, t := range targets {
		if ctx.Err() != nil {
			return
		}
		_ = database.UpdateMessageOperationTarget(t.ID, "sending", "", t.Attempts+1)
		var sendErr error
		if op.Kind == "edit" {
			sendErr = m.client.EditMessage(ctx, t.Mid, data)
		} else {
			sendErr = m.client.DeleteMessage(ctx, t.Mid)
			if maxapi.IsMessageNotFound(sendErr) {
				sendErr = nil
			}
		}
		if ctx.Err() != nil {
			return
		}
		status, errText := "sent", ""
		if sendErr != nil {
			status = "error"
			var apiErr *maxapi.APIError
			if errors.As(sendErr, &apiErr) {
				errText = fmt.Sprintf("Ошибка MAX API (код %d)", apiErr.StatusCode)
			} else {
				errText = "Ошибка MAX API"
			}
		}
		if e := database.UpdateMessageOperationTarget(t.ID, status, errText, t.Attempts+1); e != nil {
			slog.Error("failed to store operation result", "target_id", t.ID, "error", e)
		}
		op, all, loadErr := database.GetMessageOperation(id, op.UserID)
		if loadErr != nil {
			slog.Error("failed to load operation progress", "id", id, "error", loadErr)
			continue
		}
		failed := 0
		done := 0
		for _, target := range all {
			if target.Status == "error" {
				failed++
			}
			if target.Status == "sent" || target.Status == "error" {
				done++
			}
		}
		progress.Default.Publish(op.UserID, progress.Event{Type: "progress", Task: op.Kind, ID: id, Current: done, Total: op.Total, Failed: failed, Status: "running", Message: fmt.Sprintf("Обработано %d из %d", done, op.Total)})
		timer := time.NewTimer(operationDelay)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return
		}
	}
	if ctx.Err() != nil {
		return
	}
	op, all, err := database.GetMessageOperation(id, 0)
	if err != nil {
		op, all, err = database.GetMessageOperationInternal(id)
	}
	if err != nil {
		return
	}
	failed, sent := 0, 0
	for _, t := range all {
		if t.Status == "error" {
			failed++
		}
		if t.Status == "sent" {
			sent++
		}
	}
	status := "completed"
	if failed > 0 {
		status = "partial"
		if sent == 0 {
			status = "failed"
		}
	}
	if op.Kind == "edit" {
		err = database.FinalizeMessageOperation(id, status, payload.Text, payload.KeepIDs, payload.Uploads)
	} else {
		err = database.FinalizeMessageOperation(id, status, "", nil, nil)
	}
	if err != nil {
		slog.Error("failed to finalize message operation", "id", id, "error", err)
		return
	}
	msg := "Операция завершена"
	eventType := "done"
	if failed > 0 {
		msg = fmt.Sprintf("Не обработано сообщений: %d", failed)
		eventType = "error"
	}
	progress.Default.Publish(op.UserID, progress.Event{Type: eventType, Task: op.Kind, ID: id, Current: op.Total, Total: op.Total, Failed: failed, Status: status, Message: msg})
}
