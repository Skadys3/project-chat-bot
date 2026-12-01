//go:build cgo

package scheduler

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	database "eho-center/database_module"
	"eho-center/internal/maxapi"
	"eho-center/internal/queue"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func initSchedulerDB(t *testing.T) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "scheduler-test.db")
	require.NoError(t, database.Init(database.Config{Path: path, Password: "scheduler-test-password"}))
	t.Cleanup(func() {
		if db := database.GetDB(); db != nil {
			_ = db.Close()
		}
	})
}

func newTestManager(t *testing.T) *queue.Manager {
	t.Helper()
	// Контекст уже отменён: Create сохранит рассылку, но воркеры не пойдут
	// в сеть MAX.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	manager := queue.New(ctx, maxapi.NewWithOptions("test-token"), 1)
	t.Cleanup(func() {
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer shutdownCancel()
		_ = manager.Shutdown(shutdownCtx)
	})
	return manager
}

func scheduledStatus(t *testing.T, id int64) (status string, broadcastID int64) {
	t.Helper()
	err := database.GetDB().QueryRow(
		`SELECT status, COALESCE(broadcast_id, 0) FROM scheduled_messages WHERE id = ?`, id).
		Scan(&status, &broadcastID)
	require.NoError(t, err)
	return status, broadcastID
}

func TestProcessDueEnqueuesScheduledMessage(t *testing.T) {
	initSchedulerDB(t)

	payload, err := json.Marshal(scheduledPayload{
		Text:   "hello",
		ChatID: []string{"chat-1"},
		Tokens: []string{"token-1"},
		Types:  []string{"file"},
	})
	require.NoError(t, err)

	due := time.Now().Add(-time.Minute).UTC().Format(time.RFC3339)
	id, err := database.AddScheduledMessage(42, due, string(payload))
	require.NoError(t, err)

	s := New(newTestManager(t), time.Minute)
	s.processDue(context.Background())

	status, broadcastID := scheduledStatus(t, id)
	assert.NotZero(t, broadcastID, "задача должна быть связана с созданной рассылкой")
	assert.Contains(t, []string{"sending", "sent", "error"}, status)

	var storedPayload string
	require.NoError(t, database.GetDB().QueryRow(
		`SELECT payload FROM broadcasts WHERE id = ?`, broadcastID).Scan(&storedPayload))
	assert.Contains(t, storedPayload, "hello")
}

func TestProcessDueMarksInvalidPayloadAsError(t *testing.T) {
	initSchedulerDB(t)

	due := time.Now().Add(-time.Minute).UTC().Format(time.RFC3339)
	id, err := database.AddScheduledMessage(42, due, "not-json")
	require.NoError(t, err)

	s := New(newTestManager(t), time.Minute)
	s.processDue(context.Background())

	status, broadcastID := scheduledStatus(t, id)
	assert.Equal(t, "error", status)
	assert.Zero(t, broadcastID)
}

func TestProcessDueLeavesFutureMessagesPending(t *testing.T) {
	initSchedulerDB(t)

	payload, err := json.Marshal(scheduledPayload{Text: "later", ChatID: []string{"chat-1"}})
	require.NoError(t, err)
	future := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	id, err := database.AddScheduledMessage(42, future, string(payload))
	require.NoError(t, err)

	s := New(newTestManager(t), time.Minute)
	s.processDue(context.Background())

	status, broadcastID := scheduledStatus(t, id)
	assert.Equal(t, "pending", status)
	assert.Zero(t, broadcastID)
}
