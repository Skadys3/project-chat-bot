package ratelimit

import (
	"sync"
	"time"
)

// Limiter — in-memory rate limiter по ключу.
// Хранит временные метки попыток за окно window.
type Limiter struct {
	mu      sync.Mutex
	data    map[string][]time.Time
	window  time.Duration
	maxKeys int
	stop    chan struct{}
	now     func() time.Time
}

// maxKeysDefault ограничивает число ключей в памяти. При достижении предела
// новые ключи не запоминаются: иначе поток уникальных имён пользователей
// раздувал бы карту между запусками очистки.
const maxKeysDefault = 100_000

// New создаёт лимитер и запускает фоновую очистку.
func New(window time.Duration) *Limiter {
	l := &Limiter{
		data:    make(map[string][]time.Time),
		window:  window,
		maxKeys: maxKeysDefault,
		stop:    make(chan struct{}),
		now:     time.Now,
	}
	go l.cleanupLoop()
	return l
}

// Allow проверяет, можно ли сделать попытку по ключу.
// Если попыток за окно меньше max — разрешает и записывает попытку.
// Иначе — отклоняет.
func (l *Limiter) Allow(key string, max int) bool {
	return l.allowAt(key, max, l.now())
}

// allowAt — версия Allow с явным временем. Используется тестами,
// чтобы не зависеть от системных часов.
func (l *Limiter) allowAt(key string, max int, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()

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

	if _, exists := l.data[key]; !exists && len(l.data) >= l.maxKeys {
		// Карта заполнена: не запоминаем новый ключ, чтобы не расти без
		// предела. Уже известные ключи продолжают ограничиваться.
		return true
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
			l.cleanup(time.Now())
		}
	}
}

// cleanup удаляет истёкшие метки и пустые ключи.
func (l *Limiter) cleanup(now time.Time) {
	cutoff := now.Add(-l.window)

	l.mu.Lock()
	defer l.mu.Unlock()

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
}
