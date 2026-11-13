package ratelimit

import (
	"sync"
	"time"
)

// Limiter — in-memory rate limiter по ключу.
// Хранит временные метки попыток за окно window.
type Limiter struct {
	mu     sync.Mutex
	data   map[string][]time.Time
	window time.Duration
	stop   chan struct{}
}

// New создаёт лимитер и запускает фоновую очистку.
func New(window time.Duration) *Limiter {
	l := &Limiter{
		data:   make(map[string][]time.Time),
		window: window,
		stop:   make(chan struct{}),
	}
	go l.cleanupLoop()
	return l
}

// Allow проверяет, можно ли сделать попытку по ключу.
// Если попыток за окно меньше max — разрешает и записывает попытку.
// Иначе — отклоняет.
func (l *Limiter) Allow(key string, max int) bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	now := time.Now()
	cutoff := now.Add(-l.window)

	alive := l.data[key][:0]
	for _, t := range l.data[key] {
		if t.After(cutoff) {
			alive = append(alive, t)
		}
	}

	if len(alive) >= max {
		l.data[key] = alive
		return false
	}

	l.data[key] = append(alive, now)
	return true
}

// Stop останавливает фоновую очистку (для тестов / graceful shutdown).
func (l *Limiter) Stop() {
	close(l.stop)
}

func (l *Limiter) cleanupLoop() {
	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()

	for {
		select {
		case <-l.stop:
			return
		case <-ticker.C:
			cutoff := time.Now().Add(-l.window)

			l.mu.Lock()
			for key, times := range l.data {
				alive := times[:0]
				for _, t := range times {
					if t.After(cutoff) {
						alive = append(alive, t)
					}
				}
				if len(alive) == 0 {
					delete(l.data, key)
				} else {
					l.data[key] = alive
				}
			}
			l.mu.Unlock()
		}
	}
}
