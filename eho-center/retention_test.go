//go:build cgo

package main

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	database "eho-center/database_module"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestRunHistoryCleanupRemovesExpiredPeriodically проверяет пункт 6:
// retention работает не только на старте, а по таймеру.
func TestRunHistoryCleanupRemovesExpiredPeriodically(t *testing.T) {
	path := filepath.Join(t.TempDir(), "retention.db")
	require.NoError(t, database.Init(database.Config{Path: path, Password: "test-db-password"}))
	t.Cleanup(func() {
		if db := database.GetDB(); db != nil {
			_ = db.Close()
		}
	})

	db := database.GetDB().DB
	_, err := db.Exec(`INSERT INTO unic_messages(unic_id, text, attachments, date)
		VALUES (1, 'старое', 0, date('now', '-40 days'))`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO unic_messages(unic_id, text, attachments, date)
		VALUES (2, 'свежее', 0, date('now'))`)
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		runHistoryCleanup(ctx, 30, 20*time.Millisecond)
	}()
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Error("runHistoryCleanup не остановился по отмене контекста")
		}
	}()

	require.Eventually(t, func() bool {
		var count int
		if err := db.QueryRow(`SELECT COUNT(*) FROM unic_messages WHERE unic_id = 1`).Scan(&count); err != nil {
			return false
		}
		return count == 0
	}, 5*time.Second, 20*time.Millisecond, "устаревшее сообщение должно удаляться по таймеру")

	var remaining int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM unic_messages WHERE unic_id = 2`).Scan(&remaining))
	assert.Equal(t, 1, remaining, "свежее сообщение остаётся")
}
