package maxapi

import (
	"context"
	"sync"
	"time"
)

// rateLimiter — общий token bucket для всех запросов клиента.
//
// Слоты резервируются под mutex в порядке обращения, поэтому очередь
// получается FIFO по порядку резервирования. Burst задаёт число слотов,
// доступных сразу; дальше слоты выдаются не чаще одного раза в interval.
// Реализация использует виртуальное время следующего слота (GCRA), а не
// отдельный тикер: ожидающий не занимает горутину-диспетчер.
type rateLimiter struct {
	mu       sync.Mutex
	interval time.Duration
	burst    int
	tat      time.Time
	penalty  time.Time
	now      func() time.Time
	sleep    func(context.Context, time.Duration) error
}

func newRateLimiter(rps float64, burst int) *rateLimiter {
	if rps <= 0 || burst < 1 {
		return nil
	}
	interval := time.Duration(float64(time.Second) / rps)
	if interval <= 0 {
		interval = time.Nanosecond
	}
	return &rateLimiter{
		interval: interval,
		burst:    burst,
		now:      time.Now,
		sleep:    sleepContext,
	}
}

// Wait резервирует слот и ждёт его, либо возвращает ошибку контекста.
func (l *rateLimiter) Wait(ctx context.Context) error {
	if l == nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	l.mu.Lock()
	at := l.reserveLocked(l.now())
	penalty := l.penalty
	l.mu.Unlock()

	if penalty.After(at) {
		at = penalty
	}
	for {
		now := l.now()
		if !at.After(now) {
			return nil
		}
		if err := l.sleep(ctx, at.Sub(now)); err != nil {
			return err
		}

		// Пока ждали, другой запрос мог получить 429 и продлить штраф.
		l.mu.Lock()
		penalty = l.penalty
		l.mu.Unlock()
		if penalty.After(at) {
			at = penalty
		}
	}
}

// reserveLocked вычисляет ближайший разрешённый старт и сдвигает
// виртуальное время следующего слота. Вызывается под l.mu.
func (l *rateLimiter) reserveLocked(now time.Time) time.Time {
	if l.tat.Before(now) {
		l.tat = now
	}
	at := l.tat.Add(-time.Duration(l.burst-1) * l.interval)
	if at.Before(now) {
		at = now
	}
	l.tat = l.tat.Add(l.interval)
	return at
}

// Penalize запрещает старт любого запроса раньше now+d. Уже ожидающие
// вызовы проверяют штраф после пробуждения и при необходимости ждут ещё.
func (l *rateLimiter) Penalize(d time.Duration) {
	if l == nil || d <= 0 {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()

	until := l.now().Add(d)
	if until.After(l.penalty) {
		l.penalty = until
	}
	// reserveLocked вычитает (burst-1)*interval, поэтому tat должен быть
	// на столько же позже штрафа.
	minTat := until.Add(time.Duration(l.burst-1) * l.interval)
	if l.tat.Before(minTat) {
		l.tat = minTat
	}
}

func sleepContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
