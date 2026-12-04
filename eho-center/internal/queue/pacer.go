package queue

import (
	"context"
	"sync"
	"time"
)

// pacer задаёт минимальный интервал между стартами отправок одной рассылки.
//
// Слоты выдаются под mutex: каждый воркер резервирует своё время старта и
// ждёт его. Поэтому несколько воркеров не начинают запросы одновременно и
// не складывают паузу: Delay — это интервал между сообщениями рассылки, а не
// пауза после ответа каждого воркера.
type pacer struct {
	mu       sync.Mutex
	interval time.Duration
	next     time.Time
}

func newPacer(delayMillis int) *pacer {
	if delayMillis <= 0 {
		return nil
	}
	return &pacer{interval: time.Duration(delayMillis) * time.Millisecond}
}

// Wait блокирует до разрешённого времени старта или отмены контекста.
func (p *pacer) Wait(ctx context.Context) error {
	if p == nil {
		return nil
	}

	p.mu.Lock()
	now := time.Now()
	start := p.next
	if start.Before(now) {
		start = now
	}
	p.next = start.Add(p.interval)
	p.mu.Unlock()

	wait := time.Until(start)
	if wait <= 0 {
		return nil
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
