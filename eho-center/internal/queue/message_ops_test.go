//go:build cgo

package queue

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	database "eho-center/database_module"
	"eho-center/internal/maxapi"
	"eho-center/progress"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func setupOperationTest(t *testing.T, handler http.HandlerFunc) (*OperationManager, *maxapi.Client) {
	t.Helper()
	return setupOperationTestWith(t, handler)
}

func setupOperationTestWith(t *testing.T, handler http.HandlerFunc, opts ...maxapi.Option) (*OperationManager, *maxapi.Client) {
	t.Helper()

	path := filepath.Join(t.TempDir(), "operations-test.db")
	require.NoError(t, database.Init(database.Config{Path: path, Password: "test-db-password"}))

	server := httptest.NewServer(handler)
	base := []maxapi.Option{
		maxapi.WithBaseURL(server.URL),
		maxapi.WithRetryDelay(time.Millisecond),
	}
	client := maxapi.NewWithOptions("test-token", append(base, opts...)...)
	ctx, cancel := context.WithCancel(context.Background())
	manager := NewOperationManager(ctx, client, 2)

	t.Cleanup(func() {
		cancel()
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer shutdownCancel()
		_ = manager.Shutdown(shutdownCtx)
		server.Close()
		if db := database.GetDB(); db != nil {
			_ = db.Close()
		}
	})
	return manager, client
}

func TestOperationProcessesManyTargetsWithoutTimeout(t *testing.T) {
	previousDelay := operationDelay
	operationDelay = 0
	t.Cleanup(func() { operationDelay = previousDelay })

	manager, _ := setupOperationTest(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	mids := make([]string, 350)
	for i := range mids {
		mids[i] = fmt.Sprintf("mid-%03d", i)
	}
	unicID, err := database.AddNewMessagesInf(mids, "text", nil, nil, nil, nil, 0)
	require.NoError(t, err)

	id, err := manager.Create(1, "delete", unicID, map[string]any{}, mids)
	require.NoError(t, err)

	require.Eventually(t, func() bool {
		op, _, e := database.GetMessageOperation(id, 1)
		return e == nil && op.Status == "completed"
	}, 30*time.Second, 20*time.Millisecond, "операция не должна прерываться общим таймаутом")
}

func TestOperationSharesGlobalRateLimit(t *testing.T) {
	previousDelay := operationDelay
	operationDelay = 0
	t.Cleanup(func() { operationDelay = previousDelay })

	for _, kind := range []string{"edit", "delete"} {
		t.Run(kind, func(t *testing.T) {
			manager, _ := setupOperationTestWith(t, func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusOK)
			}, maxapi.WithRateLimit(5, 1))

			mids := []string{"mid-1", "mid-2", "mid-3", "mid-4"}
			unicID, err := database.AddNewMessagesInf(mids, "text", nil, nil, nil, nil, 0)
			require.NoError(t, err)

			start := time.Now()
			id, err := manager.Create(1, kind, unicID, EditPayload{Text: "new"}, mids)
			require.NoError(t, err)

			require.Eventually(t, func() bool {
				op, _, e := database.GetMessageOperation(id, 1)
				return e == nil && op.Status == "completed"
			}, 10*time.Second, 20*time.Millisecond)

			assert.GreaterOrEqual(t, time.Since(start), 550*time.Millisecond,
				"операции %s должны расходовать общий лимит клиента", kind)
		})
	}
}

func TestOperationProgressUsesCounters(t *testing.T) {
	previousDelay := operationDelay
	operationDelay = 0
	t.Cleanup(func() { operationDelay = previousDelay })

	manager, _ := setupOperationTest(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	const userID = int64(4242)
	events := progress.Default.Subscribe(userID)
	t.Cleanup(func() { progress.Default.Unsubscribe(userID, events) })

	mids := []string{"mid-1", "mid-2", "mid-3"}
	unicID, err := database.AddNewMessagesInf(mids, "text", nil, nil, nil, nil, 0)
	require.NoError(t, err)

	id, err := manager.Create(userID, "delete", unicID, map[string]any{}, mids)
	require.NoError(t, err)

	require.Eventually(t, func() bool {
		op, _, e := database.GetMessageOperation(id, userID)
		return e == nil && op.Status == "completed"
	}, 10*time.Second, 20*time.Millisecond)

	var progressEvents []progress.Event
	deadline := time.After(2 * time.Second)
collecting:
	for {
		select {
		case raw := <-events:
			var event progress.Event
			require.NoError(t, json.Unmarshal(raw, &event))
			progressEvents = append(progressEvents, event)
			if event.Type == "done" {
				break collecting
			}
		case <-deadline:
			t.Fatal("не дождались итогового события прогресса")
		}
	}

	var currents []int
	for _, event := range progressEvents {
		if event.Type != "progress" || event.Status != "running" {
			continue
		}
		assert.Equal(t, 3, event.Total)
		currents = append(currents, event.Current)
	}
	assert.Equal(t, []int{1, 2, 3}, currents)

	last := progressEvents[len(progressEvents)-1]
	assert.Equal(t, "done", last.Type)
	assert.Equal(t, 3, last.Current)
	assert.Equal(t, 3, last.Total)
	assert.Equal(t, "completed", last.Status)
}

func TestOperationSkipsTargetWhenSendingMarkFails(t *testing.T) {
	previousDelay := operationDelay
	operationDelay = 0
	t.Cleanup(func() { operationDelay = previousDelay })

	var mu sync.Mutex
	var requested []string
	manager, _ := setupOperationTest(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requested = append(requested, r.URL.Query().Get("message_id"))
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	})

	db := database.GetDB()
	_, err := db.Exec(`CREATE TABLE fail_marker(id INTEGER)`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO fail_marker(id) VALUES(1)`)
	require.NoError(t, err)
	_, err = db.Exec(`CREATE TRIGGER fail_sending BEFORE UPDATE OF status ON message_op_targets
		WHEN NEW.status = 'sending' AND (SELECT COUNT(*) FROM fail_marker) > 0
		BEGIN
			DELETE FROM fail_marker;
			SELECT RAISE(FAIL, 'injected sending failure');
		END`)
	require.NoError(t, err)

	mids := []string{"mid-skip", "mid-send"}
	unicID, err := database.AddNewMessagesInf(mids, "text", nil, nil, nil, nil, 0)
	require.NoError(t, err)

	id, err := manager.Create(1, "delete", unicID, map[string]any{}, mids)
	require.NoError(t, err)

	require.Eventually(t, func() bool {
		op, _, e := database.GetMessageOperationInternal(id)
		return e == nil && op.Status == "partial"
	}, 5*time.Second, 20*time.Millisecond)

	mu.Lock()
	got := append([]string(nil), requested...)
	mu.Unlock()
	assert.Equal(t, []string{"mid-send"}, got,
		"запрос не должен уходить для цели, которую не удалось пометить sending")

	_, targets, err := database.GetMessageOperationInternal(id)
	require.NoError(t, err)
	require.Len(t, targets, 2)
	assert.Equal(t, "pending", targets[0].Status, "пропущенная цель ждёт следующей попытки")
	assert.Equal(t, "sent", targets[1].Status)

	retried, err := manager.Retry(id, 1)
	require.NoError(t, err)
	assert.Equal(t, 1, retried)

	require.Eventually(t, func() bool {
		op, _, e := database.GetMessageOperationInternal(id)
		return e == nil && op.Status == "completed"
	}, 5*time.Second, 20*time.Millisecond)

	mu.Lock()
	got = append([]string(nil), requested...)
	mu.Unlock()
	assert.Equal(t, []string{"mid-send", "mid-skip"}, got)
}

func TestOperationDoesNotBlockBroadcast(t *testing.T) {
	release := make(chan struct{})
	opStarted := make(chan struct{}, 1)
	var sends atomic.Int32
	manager := setupQueueTest(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			select {
			case opStarted <- struct{}{}:
			default:
			}
			<-release
			w.WriteHeader(http.StatusOK)
			return
		}
		sends.Add(1)
		_, _ = w.Write([]byte(`{"message":{"body":{"mid":"mid-send"}}}`))
	})

	opCtx, opCancel := context.WithCancel(context.Background())
	opManager := NewOperationManagerWithPool(opCtx, manager.client)
	t.Cleanup(func() {
		opCancel()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = opManager.Shutdown(shutdownCtx)
	})

	released := false
	defer func() {
		if !released {
			close(release)
		}
	}()

	unicID, err := database.AddNewMessagesInf([]string{"mid-op"}, "text", nil, nil, nil, nil, 0)
	require.NoError(t, err)
	id, err := opManager.Create(1, "delete", unicID, map[string]any{}, []string{"mid-op"})
	require.NoError(t, err)

	select {
	case <-opStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("операция не начала запрос к MAX API")
	}

	broadcastID, err := manager.Create(1, "send", Message{Text: "hello", ChatIDs: []string{"chat-a"}}, 0)
	require.NoError(t, err)
	broadcast := waitForBroadcast(t, broadcastID, "completed")
	assert.Equal(t, 1, broadcast.Sent)
	assert.EqualValues(t, 1, sends.Load(), "рассылка должна пройти, пока операция занимает свой семафор")

	close(release)
	released = true
	require.Eventually(t, func() bool {
		op, _, e := database.GetMessageOperationInternal(id)
		return e == nil && op.Status == "completed"
	}, 5*time.Second, 20*time.Millisecond)
}

func TestOperationInterruptedByShutdownResumesOnStart(t *testing.T) {
	previousDelay := operationDelay
	operationDelay = time.Minute
	t.Cleanup(func() { operationDelay = previousDelay })

	manager, client := setupOperationTest(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	mids := []string{"mid-a", "mid-b"}
	unicID, err := database.AddNewMessagesInf(mids, "text", nil, nil, nil, nil, 0)
	require.NoError(t, err)

	id, err := manager.Create(1, "delete", unicID, map[string]any{}, mids)
	require.NoError(t, err)

	// Ждём, пока первая цель отправлена, а воркер стоит на паузе перед второй.
	require.Eventually(t, func() bool {
		_, targets, e := database.GetMessageOperation(id, 1)
		if e != nil || len(targets) != 2 {
			return false
		}
		return targets[0].Status == "sent" && targets[1].Status == "pending"
	}, 5*time.Second, 10*time.Millisecond)

	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer shutdownCancel()
	require.NoError(t, manager.Shutdown(shutdownCtx))

	op, _, err := database.GetMessageOperation(id, 1)
	require.NoError(t, err)
	assert.Equal(t, "running", op.Status, "прерванная операция должна остаться running до восстановления")

	operationDelay = 0
	resumeCtx, resumeCancel := context.WithCancel(context.Background())
	resumed := NewOperationManager(resumeCtx, client, 2)
	t.Cleanup(func() {
		resumeCancel()
		stopCtx, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		_ = resumed.Shutdown(stopCtx)
	})
	resumed.Start()

	require.Eventually(t, func() bool {
		op, _, e := database.GetMessageOperation(id, 1)
		return e == nil && op.Status == "completed"
	}, 5*time.Second, 20*time.Millisecond, "операция должна восстановиться после старта")
}
