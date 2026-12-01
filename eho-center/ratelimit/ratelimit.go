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
	maxAge  time.Duration
	maxKeys int
	stop    chan struct{}
	now     func() time.Time
}

// maxKeysDefault ограничивает число ключей в памяти. При достижении предела
// новые ключи не запоминаются: иначе поток уникальных имён пользователей
// раздувал бы карту между запусками очистки.
const maxKeysDefault = 100_000

// maxKeyAgeDefault — жёсткий срок жизни ключа. Даже если окно настроено
// больше суток, старые метки перестают учитываться.
const maxKeyAgeDefault = 24 * time.Hour

// New создаёт лимитер и запускает фоновую очистку.
func New(window time.Duration) *Limiter {
	l := &Limiter{
		data:    make(map[string][]time.Time),
		window:  window,
		maxAge:  maxKeyAgeDefault,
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

// Exceeded сообщает, исчерпан ли лимит по ключу, не записывая попытку.
// Используется для входа: проверка идёт до аутентификации, а попытка
// засчитывается только при ошибке пароля.
func (l *Limiter) Exceeded(key string, max int) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.pruneLocked(key, l.now())
	return len(l.data[key]) >= max
}

// Record записывает неудачную попытку по ключу.
func (l *Limiter) Record(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	l.pruneLocked(key, now)
	if _, exists := l.data[key]; !exists && len(l.data) >= l.maxKeys {
		return
	}
	l.data[key] = append(l.data[key], now)
}

// Reset удаляет историю ключа, например после успешного входа.
func (l *Limiter) Reset(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.data, key)
}

// allowAt — версия Allow с явным временем. Используется тестами,
// чтобы не зависеть от системных часов.
func (l *Limiter) allowAt(key string, max int, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	l.pruneLocked(key, now)
	if len(l.data[key]) >= max {
		return false
	}
	if _, exists := l.data[key]; !exists && len(l.data) >= l.maxKeys {
		// Карта заполнена: не запоминаем новый ключ, чтобы не расти без
		// предела. Уже известные ключи продолжают ограничиваться.
		return true
	}

	l.data[key] = append(l.data[key], now)
	return true
}

// pruneLocked оставляет только метки в пределах окна и жёсткого срока
// жизни ключа. Вызывается под l.mu.
func (l *Limiter) pruneLocked(key string, now time.Time) {
	window := l.window
	if l.maxAge > 0 && l.maxAge < window {
		window = l.maxAge
	}
	cutoff := now.Add(-window)

	times, ok := l.data[key]
	if !ok {
		return
	}
	alive := times[:0]
	for _, t := range times {
		if t.After(cutoff) {
			alive = append(alive, t)
		}
	}
	if len(alive) == 0 {
		delete(l.data, key)
		return
	}
	l.data[key] = alive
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
	l.mu.Lock()
	defer l.mu.Unlock()

	for key := range l.data {
		l.pruneLocked(key, now)
	}
}
