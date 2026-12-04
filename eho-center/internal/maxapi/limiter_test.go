package maxapi

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sort"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeLimiterClock struct {
	mu    sync.Mutex
	now   time.Time
	slept []time.Duration
}

func newFakeLimiterClock() *fakeLimiterClock {
	return &fakeLimiterClock{now: time.Unix(0, 0)}
}

func (f *fakeLimiterClock) Now() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.now
}

func (f *fakeLimiterClock) Sleep(ctx context.Context, d time.Duration) error {
	f.mu.Lock()
	f.now = f.now.Add(d)
	f.slept = append(f.slept, d)
	f.mu.Unlock()
	return ctx.Err()
}

func (f *fakeLimiterClock) Sleeps() []time.Duration {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]time.Duration(nil), f.slept...)
}

func TestRateLimiterBurstAndRate(t *testing.T) {
	limiter := newRateLimiter(10, 3)
	clock := newFakeLimiterClock()
	limiter.now = clock.Now
	limiter.sleep = clock.Sleep
	ctx := context.Background()

	for i := 0; i < 3; i++ {
		require.NoError(t, limiter.Wait(ctx), "burst-слот %d", i)
	}
	assert.Empty(t, clock.Sleeps(), "burst не должен ждать")

	require.NoError(t, limiter.Wait(ctx))
	require.NoError(t, limiter.Wait(ctx))
	assert.Equal(t, []time.Duration{100 * time.Millisecond, 100 * time.Millisecond}, clock.Sleeps())
}

func TestRateLimiterReservationsAreFIFO(t *testing.T) {
	limiter := newRateLimiter(2, 1)
	base := time.Unix(0, 0)

	got := make([]time.Time, 0, 4)
	for i := 0; i < 4; i++ {
		got = append(got, limiter.reserveLocked(base))
	}

	assert.Equal(t, base, got[0])
	assert.Equal(t, base.Add(500*time.Millisecond), got[1])
	assert.Equal(t, base.Add(time.Second), got[2])
	assert.Equal(t, base.Add(1500*time.Millisecond), got[3])
}

func TestRateLimiterPenalize(t *testing.T) {
	limiter := newRateLimiter(10, 1)
	clock := newFakeLimiterClock()
	limiter.now = clock.Now
	limiter.sleep = clock.Sleep

	limiter.Penalize(500 * time.Millisecond)
	require.NoError(t, limiter.Wait(context.Background()))
	assert.Equal(t, []time.Duration{500 * time.Millisecond}, clock.Sleeps())
}

func TestRateLimiterCancel(t *testing.T) {
	limiter := newRateLimiter(1, 1)
	require.NoError(t, limiter.Wait(context.Background()))

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(10 * time.Millisecond)
		cancel()
	}()
	start := time.Now()
	err := limiter.Wait(ctx)
	require.ErrorIs(t, err, context.Canceled)
	assert.Less(t, time.Since(start), 500*time.Millisecond)
}

func TestRateLimiterSlidingWindow(t *testing.T) {
	limiter := newRateLimiter(20, 3)
	clock := newFakeLimiterClock()
	limiter.now = clock.Now
	limiter.sleep = clock.Sleep

	// Wait последовательный, поэтому виртуальное время после возврата —
	// это фактический старт запроса.
	starts := make([]time.Time, 0, 500)
	for i := 0; i < 500; i++ {
		require.NoError(t, limiter.Wait(context.Background()))
		starts = append(starts, clock.Now())
	}

	// 500 запросов при 20 rps и burst 3 занимают не меньше 24.85 секунды.
	assert.GreaterOrEqual(t, starts[len(starts)-1].Sub(starts[0]), 24_850*time.Millisecond)

	max := 0
	j := 0
	for i := range starts {
		if j < i {
			j = i
		}
		for j < len(starts) && starts[j].Sub(starts[i]) < time.Second {
			j++
		}
		if n := j - i; n > max {
			max = n
		}
	}
	assert.LessOrEqual(t, max, 23, "за любую секунду не больше burst+rps стартов")
}

func TestRateLimitPenalty(t *testing.T) {
	assert.Equal(t, time.Second, rateLimitPenalty(1, time.Second))
	assert.Equal(t, 30*time.Second, rateLimitPenalty(1, time.Minute))
	assert.Equal(t, 500*time.Millisecond, rateLimitPenalty(1, 0))
	assert.Equal(t, time.Second, rateLimitPenalty(2, 0))
	assert.Equal(t, 30*time.Second, rateLimitPenalty(10, 0))
}

type countHandler struct {
	mu    sync.Mutex
	count int
}

func (h *countHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h *countHandler) Handle(context.Context, slog.Record) error {
	h.mu.Lock()
	h.count++
	h.mu.Unlock()
	return nil
}

func (h *countHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *countHandler) WithGroup(string) slog.Handler      { return h }

func TestRateWarningIsThrottled(t *testing.T) {
	handler := &countHandler{}
	previous := slog.Default()
	slog.SetDefault(slog.New(handler))
	t.Cleanup(func() { slog.SetDefault(previous) })

	client := NewWithOptions("test-token")
	client.warnRateLimited(time.Second)
	client.warnRateLimited(time.Second)
	client.warnRateLimited(time.Second)

	handler.mu.Lock()
	defer handler.mu.Unlock()
	assert.Equal(t, 1, handler.count, "предупреждение о 429 не чаще раза в секунду")
}

func maxInWindow(times []time.Time, window time.Duration) int {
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

func TestClientRateLimitSlidingWindowIntegration(t *testing.T) {
	var mu sync.Mutex
	var arrivals []time.Time
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		arrivals = append(arrivals, time.Now())
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(server.Close)

	client := NewWithOptions(
		"test-token",
		WithBaseURL(server.URL),
		WithRetryDelay(0),
		WithRateLimit(20, 3),
	)

	const requests = 40
	var wg sync.WaitGroup
	errs := make(chan error, requests)
	start := time.Now()
	for i := 0; i < requests; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp, err := client.do(context.Background(), func() (*http.Request, error) {
				return http.NewRequest(http.MethodGet, server.URL+"/ping", nil)
			})
			if err == nil {
				_ = resp.Body.Close()
			}
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}

	assert.GreaterOrEqual(t, time.Since(start), 1700*time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	assert.LessOrEqual(t, maxInWindow(arrivals, time.Second), 23,
		"MAX_RPS=20 и burst=3 не должны давать больше 23 запросов за секунду")
}

func TestDoHonoursRetryAfterAndPenalizesLimiter(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(server.Close)

	limiter := newRateLimiter(100, 1)
	client := NewWithOptions(
		"test-token",
		WithBaseURL(server.URL),
		WithRetryDelay(0),
	)
	client.limiter = limiter

	start := time.Now()
	resp, err := client.do(context.Background(), func() (*http.Request, error) {
		return http.NewRequest(http.MethodGet, server.URL+"/ping", nil)
	})
	require.NoError(t, err)
	_ = resp.Body.Close()

	assert.Equal(t, int32(2), calls.Load())
	assert.GreaterOrEqual(t, time.Since(start), 900*time.Millisecond,
		"повтор после 429 должен ждать Retry-After")
}
