//go:build cgo

package queue

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	database "eho-center/database_module"
	"eho-center/internal/maxapi"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func setupQueueTest(t *testing.T, handler http.HandlerFunc) *Manager {
	t.Helper()
	return setupQueueTestWith(t, handler, 1)
}

func setupQueueTestWith(t *testing.T, handler http.HandlerFunc, concurrency int, opts ...maxapi.Option) *Manager {
	t.Helper()

	path := filepath.Join(t.TempDir(), "queue-test.db")
	require.NoError(t, database.Init(database.Config{Path: path, Password: "test-db-password"}))

	server := httptest.NewServer(handler)
	base := []maxapi.Option{
		maxapi.WithBaseURL(server.URL),
		maxapi.WithRetryDelay(time.Millisecond),
	}
	client := maxapi.NewWithOptions("test-token", append(base, opts...)...)
	ctx, cancel := context.WithCancel(context.Background())
	manager := New(ctx, client, concurrency)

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
	return manager
}

func waitForBroadcast(t *testing.T, id int64, statuses ...string) *database.Broadcast {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	var last *database.Broadcast
	var lastErr error
	for time.Now().Before(deadline) {
		broadcast, err := database.GetBroadcast(id)
		if err != nil {
			lastErr = err
		} else {
			last = broadcast
			for _, status := range statuses {
				if broadcast.Status == status {
					return broadcast
				}
			}
		}
		time.Sleep(10 * time.Millisecond)
	}

	status := "<nil>"
	if last != nil {
		status = last.Status
	}
	t.Fatalf("broadcast %d has status %q (err %v), want one of %v", id, status, lastErr, statuses)
	return nil
}

func TestBroadcastSuccess(t *testing.T) {
	manager := setupQueueTest(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "test-token", r.Header.Get("Authorization"))
		// MAX возвращает уникальный mid для каждого отправленного сообщения.
		_, _ = w.Write([]byte(`{"message":{"body":{"mid":"mid-` + r.URL.Query().Get("chat_id") + `"}}}`))
	})

	id, err := manager.Create(1, "send", Message{Text: "hello", ChatIDs: []string{"chat-a", "chat-b"}}, 0)
	require.NoError(t, err)

	broadcast := waitForBroadcast(t, id, "completed")
	assert.Equal(t, 2, broadcast.Total)
	assert.Equal(t, 2, broadcast.Sent)
	assert.Equal(t, 0, broadcast.Failed)
	assert.Positive(t, broadcast.HistoryID)

	targets, err := database.GetBroadcastTargets(id)
	require.NoError(t, err)
	require.Len(t, targets, 2)
	assert.Equal(t, "mid-chat-a", targets[0].Mid)
	assert.Equal(t, "mid-chat-b", targets[1].Mid)
	for _, target := range targets {
		assert.Equal(t, "sent", target.Status)
		assert.Equal(t, 1, target.Attempts)
	}

	var historyCount, linkCount int
	db := database.GetDB()
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM unic_messages`).Scan(&historyCount))
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM all_messages`).Scan(&linkCount))
	assert.Equal(t, 1, historyCount)
	assert.Equal(t, 2, linkCount)
}

func TestBroadcastRetriesAfter429(t *testing.T) {
	var requests int32
	manager := setupQueueTest(t, func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&requests, 1) == 1 {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		_, _ = w.Write([]byte(`{"message":{"body":{"mid":"mid-after-429"}}}`))
	})

	id, err := manager.Create(1, "send", Message{Text: "hello", ChatIDs: []string{"chat-a"}}, 0)
	require.NoError(t, err)

	broadcast := waitForBroadcast(t, id, "completed")
	assert.Equal(t, 1, broadcast.Sent)
	assert.EqualValues(t, 2, atomic.LoadInt32(&requests))
}

func TestBroadcastPartialFailureAndRetry(t *testing.T) {
	var fail atomic.Bool
	fail.Store(true)

	manager := setupQueueTest(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("chat_id") == "bad-chat" && fail.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_, _ = w.Write([]byte(`{"message":{"body":{"mid":"mid-ok"}}}`))
	})

	id, err := manager.Create(
		1, "send",
		Message{Text: "hello", ChatIDs: []string{"good-chat", "bad-chat"}},
		0,
	)
	require.NoError(t, err)

	failed := waitForBroadcast(t, id, "partial")
	assert.Equal(t, 2, failed.Total)
	assert.Equal(t, 1, failed.Sent)
	assert.Equal(t, 1, failed.Failed)

	targets, err := database.GetBroadcastTargets(id)
	require.NoError(t, err)
	require.Len(t, targets, 2)
	statusByChat := make(map[string]database.BroadcastTarget, len(targets))
	for _, target := range targets {
		statusByChat[target.ChatID] = target
	}
	assert.Equal(t, "sent", statusByChat["good-chat"].Status)
	assert.Equal(t, "error", statusByChat["bad-chat"].Status)
	assert.NotEmpty(t, statusByChat["bad-chat"].Error)

	fail.Store(false)
	retried, err := database.RetryFailedBroadcast(id, 1)
	require.NoError(t, err)
	assert.Equal(t, int64(1), retried)
	manager.Enqueue(id)

	completed := waitForBroadcast(t, id, "completed")
	assert.Equal(t, "completed", completed.Status)
	assert.Equal(t, 2, completed.Sent)
	assert.Equal(t, 0, completed.Failed)

	targets, err = database.GetBroadcastTargets(id)
	require.NoError(t, err)
	for _, target := range targets {
		assert.Equal(t, "sent", target.Status, target.ChatID)
	}
}

func TestBroadcastDelayLimitsSendRate(t *testing.T) {
	var mu sync.Mutex
	var starts []time.Time
	manager := setupQueueTestWith(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		starts = append(starts, time.Now())
		mu.Unlock()
		_, _ = w.Write([]byte(`{"message":{"body":{"mid":"mid"}}}`))
	}, 10)

	chats := make([]string, 10)
	for i := range chats {
		chats[i] = fmt.Sprintf("chat-%02d", i)
	}

	id, err := manager.Create(1, "send", Message{Text: "hello", ChatIDs: chats, Delay: 200}, 0)
	require.NoError(t, err)
	waitForBroadcast(t, id, "completed")

	mu.Lock()
	defer mu.Unlock()
	require.Len(t, starts, len(chats))
	sort.Slice(starts, func(i, j int) bool { return starts[i].Before(starts[j]) })

	elapsed := starts[len(starts)-1].Sub(starts[0])
	rate := float64(len(starts)-1) / elapsed.Seconds()
	assert.GreaterOrEqual(t, elapsed, 1600*time.Millisecond, "10 сообщений с паузой 200 мс не могут уйти быстрее 1,8 с")
	assert.LessOrEqual(t, rate, 5.2, "пауза 200 мс ограничивает одну рассылку примерно 5 сообщениями в секунду")
}

func maxRequestsInWindow(times []time.Time, window time.Duration) int {
	sorted := append([]time.Time(nil), times...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Before(sorted[j]) })
	max, j := 0, 0
	for i := range sorted {
		if j < i {
			j = i
		}
		for j < len(sorted) && sorted[j].Sub(sorted[i]) < window {
			j++
		}
		if n := j - i; n > max {
			max = n
		}
	}
	return max
}

func TestFiveBroadcastsRespectGlobalLimit(t *testing.T) {
	var mu sync.Mutex
	var arrivals []time.Time
	manager := setupQueueTestWith(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		arrivals = append(arrivals, time.Now())
		mu.Unlock()
		_, _ = w.Write([]byte(`{"message":{"body":{"mid":"mid"}}}`))
	}, 10, maxapi.WithRateLimit(20, 3))

	const broadcasts, recipients = 5, 20
	ids := make([]int64, 0, broadcasts)
	for b := 0; b < broadcasts; b++ {
		chats := make([]string, recipients)
		for i := range chats {
			chats[i] = fmt.Sprintf("b%d-chat-%02d", b, i)
		}
		id, err := manager.Create(1, "send", Message{Text: "hello", ChatIDs: chats}, 0)
		require.NoError(t, err)
		ids = append(ids, id)
	}

	for _, id := range ids {
		broadcast := waitForBroadcast(t, id, "completed")
		assert.Equal(t, recipients, broadcast.Sent)
	}

	mu.Lock()
	defer mu.Unlock()
	require.Len(t, arrivals, broadcasts*recipients)
	assert.LessOrEqual(t, maxRequestsInWindow(arrivals, time.Second), 23,
		"пять параллельных рассылок делят общий лимит MAX")
}

func TestBroadcastWithoutDelayIsLimitedByClientOnly(t *testing.T) {
	manager := setupQueueTestWith(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"message":{"body":{"mid":"mid"}}}`))
	}, 10, maxapi.WithRateLimit(5, 1))

	chats := []string{"chat-a", "chat-b", "chat-c", "chat-d"}
	start := time.Now()
	id, err := manager.Create(1, "send", Message{Text: "hello", ChatIDs: chats}, 0)
	require.NoError(t, err)
	waitForBroadcast(t, id, "completed")

	assert.GreaterOrEqual(t, time.Since(start), 500*time.Millisecond,
		"при Delay=0 отправки ограничивает только общий лимитер MAX")
}

func TestTruncateErrorUsesRunes(t *testing.T) {
	value := strings.Repeat("я", 501)
	got := truncateError(value)
	assert.Equal(t, 500, utf8.RuneCountInString(got))
	assert.True(t, utf8.ValidString(got))
	assert.Equal(t, strings.Repeat("я", 500), got)
}

func TestBroadcastCancel(t *testing.T) {
	started := make(chan struct{}, 1)
	manager := setupQueueTest(t, func(w http.ResponseWriter, r *http.Request) {
		started <- struct{}{}
		select {
		case <-r.Context().Done():
		case <-time.After(time.Second):
		}
		_, _ = w.Write([]byte(`{"message":{"body":{"mid":"mid-ok"}}}`))
	})

	id, err := manager.Create(
		1, "send",
		Message{Text: "hello", ChatIDs: []string{"chat-a", "chat-b", "chat-c", "chat-d"}},
		0,
	)
	require.NoError(t, err)

	waitForBroadcast(t, id, "running")
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("MAX API request did not start")
	}
	cancelled, err := database.CancelBroadcast(id, 1)
	require.NoError(t, err)
	require.True(t, cancelled)
	manager.Cancel(id)

	broadcast := waitForBroadcast(t, id, "cancelled")
	assert.Equal(t, "cancelled", broadcast.Status)
	deadline := time.Now().Add(2 * time.Second)
	for {
		manager.mu.Lock()
		_, active := manager.active[id]
		manager.mu.Unlock()
		if !active || time.Now().After(deadline) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	targets, err := database.GetBroadcastTargets(id)
	require.NoError(t, err)
	cancelledTargets := 0
	sendingTargets := 0
	errorTargets := 0
	for _, target := range targets {
		switch target.Status {
		case "cancelled":
			cancelledTargets++
		case "sending":
			sendingTargets++
		case "error":
			errorTargets++
		}
	}
	assert.Positive(t, cancelledTargets, "неотправленные адресаты должны быть помечены cancelled")
	assert.Equal(t, 1, sendingTargets, "цель с неизвестным результатом должна остаться sending")
	assert.Zero(t, errorTargets, "отмена не должна помечать цель ошибочной")

	retried, err := database.RetryFailedBroadcast(id, 1)
	require.NoError(t, err)
	assert.Zero(t, retried, "повтор ошибок не должен затрагивать цели sending")
}

func TestManagerRecoversStuckBroadcast(t *testing.T) {
	manager := setupQueueTest(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"message":{"body":{"mid":"mid-recovered"}}}`))
	})

	payload, err := json.Marshal(Message{Text: "recover", ChatIDs: []string{"stuck-chat"}})
	require.NoError(t, err)
	id, err := database.CreateBroadcast(1, "send", string(payload), []string{"stuck-chat"}, 0)
	require.NoError(t, err)

	started, err := database.MarkBroadcastRunning(id)
	require.NoError(t, err)
	require.True(t, started)
	_, err = database.GetDB().Exec(
		`UPDATE broadcasts SET started_at = ? WHERE id = ?`,
		time.Now().Add(-time.Hour).UTC().Format(time.RFC3339), id)
	require.NoError(t, err)

	manager.Start()

	broadcast := waitForBroadcast(t, id, "completed")
	assert.Equal(t, 1, broadcast.Sent)
	assert.Equal(t, 0, broadcast.Failed)
}

func TestUpdateTargetRetriesOnce(t *testing.T) {
	calls := 0
	updateTarget(func() error {
		calls++
		if calls == 1 {
			return errors.New("injected failure")
		}
		return nil
	})
	assert.Equal(t, 2, calls, "после ошибки запись статуса повторяется один раз")
}

func TestUpdateTargetStopsAfterSecondFailure(t *testing.T) {
	calls := 0
	updateTarget(func() error {
		calls++
		return errors.New("injected failure")
	})
	assert.Equal(t, 2, calls, "вторая ошибка логируется, но новых попыток нет")
}

func TestBroadcastRetriesTargetStatusUpdate(t *testing.T) {
	manager := setupQueueTest(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"message":{"body":{"mid":"mid-retry"}}}`))
	})

	db := database.GetDB()
	// Маркер и триггер роняют ровно одну запись терминального статуса.
	// MarkBroadcastTargetSending ставит 'sending' и под условие не попадает.
	_, err := db.Exec(`CREATE TABLE fail_marker(id INTEGER)`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO fail_marker(id) VALUES(1)`)
	require.NoError(t, err)
	_, err = db.Exec(`CREATE TRIGGER fail_once BEFORE UPDATE OF status ON broadcast_targets
		WHEN NEW.status IN ('sent', 'error') AND (SELECT COUNT(*) FROM fail_marker) > 0
		BEGIN
			DELETE FROM fail_marker;
			SELECT RAISE(FAIL, 'injected update failure');
		END`)
	require.NoError(t, err)

	id, err := manager.Create(1, "send", Message{Text: "hello", ChatIDs: []string{"chat-a"}}, 0)
	require.NoError(t, err)

	broadcast := waitForBroadcast(t, id, "completed")
	assert.Equal(t, 1, broadcast.Sent)

	var marker int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM fail_marker`).Scan(&marker))
	assert.Zero(t, marker, "сбой записи должен был случиться, а повтор — восстановить статус")
}
