package ratelimit

import (
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAllowHonorsWindowAndLimit(t *testing.T) {
	limiter := New(time.Minute)
	defer limiter.Stop()

	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	limiter.now = func() time.Time { return now }

	require.True(t, limiter.Allow("client-a", 2))
	require.True(t, limiter.Allow("client-a", 2))
	assert.False(t, limiter.Allow("client-a", 2), "третья попытка в окне должна быть отклонена")

	assert.True(t, limiter.Allow("client-b", 2), "лимит одного ключа не влияет на другой")

	// Сдвигаем время за пределы окна: старые попытки больше не учитываются.
	now = now.Add(61 * time.Second)
	assert.True(t, limiter.Allow("client-a", 2))
	assert.True(t, limiter.Allow("client-a", 2))
	assert.False(t, limiter.Allow("client-a", 2))
}

func TestCleanupRemovesExpiredKeysOnly(t *testing.T) {
	limiter := New(time.Minute)
	defer limiter.Stop()

	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	require.True(t, limiter.allowAt("expired", 5, now.Add(-2*time.Minute)))
	require.True(t, limiter.allowAt("active", 5, now))

	limiter.cleanup(now)

	limiter.mu.Lock()
	defer limiter.mu.Unlock()

	_, expiredExists := limiter.data["expired"]
	_, activeExists := limiter.data["active"]
	assert.False(t, expiredExists, "ключ без живых попыток должен быть удалён")
	assert.True(t, activeExists, "ключ с живой попыткой должен остаться")
	assert.Len(t, limiter.data["active"], 1)
}

func TestCleanupKeepsRecentAttempts(t *testing.T) {
	limiter := New(time.Minute)
	defer limiter.Stop()

	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	require.True(t, limiter.allowAt("client", 5, now.Add(-90*time.Second)))
	require.True(t, limiter.allowAt("client", 5, now.Add(-10*time.Second)))

	limiter.cleanup(now)

	limiter.mu.Lock()
	defer limiter.mu.Unlock()

	require.Len(t, limiter.data["client"], 1)
	assert.True(t, limiter.data["client"][0].Equal(now.Add(-10*time.Second)))
}

func TestAllowIsSafeForConcurrentUse(t *testing.T) {
	limiter := New(time.Minute)
	defer limiter.Stop()

	const goroutines = 50
	const limit = 10
	var allowed int
	var mu sync.Mutex
	var wg sync.WaitGroup
	for i := 0; i < goroutines; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if limiter.Allow("shared", limit) {
				mu.Lock()
				allowed++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()

	assert.Equal(t, limit, allowed)
}
func TestLimiterBoundsNumberOfKeys(t *testing.T) {
	limiter := New(time.Minute)
	defer limiter.Stop()
	limiter.maxKeys = 2

	require.True(t, limiter.Allow("client-a", 5))
	require.True(t, limiter.Allow("client-b", 5))
	// Карта заполнена: новый ключ не запоминается, но запрос не блокируется.
	require.True(t, limiter.Allow("client-c", 5))
	assert.Len(t, limiter.data, 2)

	// Известный ключ по-прежнему ограничивается.
	for i := 0; i < 4; i++ {
		require.True(t, limiter.Allow("client-a", 5))
	}
	assert.False(t, limiter.Allow("client-a", 5))
}

func TestExceededRecordAndReset(t *testing.T) {
	limiter := New(time.Minute)
	defer limiter.Stop()

	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	limiter.now = func() time.Time { return now }

	// Проверка не записывает попытку.
	assert.False(t, limiter.Exceeded("user|1", 2))
	assert.False(t, limiter.Exceeded("user|1", 2))
	limiter.Record("user|1")
	assert.False(t, limiter.Exceeded("user|1", 2))
	limiter.Record("user|1")
	assert.True(t, limiter.Exceeded("user|1", 2))

	// Успешный вход сбрасывает историю.
	limiter.Reset("user|1")
	assert.False(t, limiter.Exceeded("user|1", 2))

	// После окна старые неудачи не учитываются.
	limiter.Record("user|1")
	now = now.Add(61 * time.Second)
	assert.False(t, limiter.Exceeded("user|1", 2))
}

func TestHardKeyAgeLimitsLifetime(t *testing.T) {
	limiter := New(48 * time.Hour)
	defer limiter.Stop()

	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	limiter.now = func() time.Time { return now }
	limiter.maxAge = time.Hour

	limiter.Record("old")
	now = now.Add(2 * time.Hour)
	assert.False(t, limiter.Exceeded("old", 1), "ключ старше maxAge должен считаться пустым")
	limiter.cleanup(now)
	limiter.mu.Lock()
	defer limiter.mu.Unlock()
	assert.NotContains(t, limiter.data, "old")
}
