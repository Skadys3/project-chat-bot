// Package progress — шина событий прогресса долгих операций.
//
// Каждая задача идентифицируется task_id. Подписчики (SSE-обработчики)
// получают события через канал. Издатели (обработчики API) шлют события
// через Publish, не блокируясь, если подписчик не успевает.
package progress

import (
	"encoding/json"
	"sync"
)

// Event — одно событие прогресса.
type Event struct {
	Type    string `json:"type"`           // "progress" | "done" | "error" | "notice"
	Task    string `json:"task,omitempty"` // "send", "edit", "delete", "schedule"
	ID      int64  `json:"id,omitempty"`   // идентификатор рассылки в очереди
	Current int    `json:"current"`        // сколько обработано
	Total   int    `json:"total"`          // всего
	Failed  int    `json:"failed,omitempty"`
	Status  string `json:"status,omitempty"` // итоговый статус рассылки
	Message string `json:"message"`          // текст для уведомления
}

// Broker — реестр подписчиков.
type Broker struct {
	mu      sync.RWMutex
	clients map[int64]map[chan []byte]struct{}
}

var Default = &Broker{clients: make(map[int64]map[chan []byte]struct{})}

// Subscribe открывает канал для пользователя userID.
func (b *Broker) Subscribe(userID int64) chan []byte {
	ch := make(chan []byte, 16)
	b.mu.Lock()
	if b.clients[userID] == nil {
		b.clients[userID] = make(map[chan []byte]struct{})
	}
	b.clients[userID][ch] = struct{}{}
	b.mu.Unlock()
	return ch
}

// Unsubscribe закрывает канал.
func (b *Broker) Unsubscribe(userID int64, ch chan []byte) {
	b.mu.Lock()
	if set, ok := b.clients[userID]; ok {
		delete(set, ch)
		if len(set) == 0 {
			delete(b.clients, userID)
		}
	}
	close(ch)
	b.mu.Unlock()
}

// Publish шлёт событие конкретному пользователю (0 - всем).
func (b *Broker) Publish(userID int64, payload any) {
	data, err := json.Marshal(payload)
	if err != nil {
		return
	}

	b.mu.RLock()
	defer b.mu.RUnlock()

	// Если 0, шлем всем
	if userID == 0 {
		for _, set := range b.clients {
			for ch := range set {
				select {
				case ch <- data:
				default:
				}
			}
		}
		return
	}

	// Иначе только конкретному юзеру
	if set, ok := b.clients[userID]; ok {
		for ch := range set {
			select {
			case ch <- data:
			default:
			}
		}
	}
}
