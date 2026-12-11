package session

import (
	"context"
	"sync"
	"time"
)

const sweepEvery = time.Minute

// MemoryStore keeps sessions in this process. They are lost on restart and
// not shared between instances; use a shared store for more than one.
type MemoryStore struct {
	mu        sync.Mutex
	items     map[string]memItem
	nextSweep time.Time
}

type memItem struct {
	data    []byte
	expires time.Time
}

// NewMemoryStore returns an empty MemoryStore. Expired sessions are removed
// as the store is used; it starts no goroutine.
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{items: map[string]memItem{}}
}

// Get implements Store.
func (m *MemoryStore) Get(_ context.Context, id string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	it, ok := m.items[id]
	if !ok {
		return nil, nil
	}
	if !time.Now().Before(it.expires) {
		delete(m.items, id)
		return nil, nil
	}
	return append([]byte(nil), it.data...), nil
}

// Set implements Store.
func (m *MemoryStore) Set(_ context.Context, id string, data []byte, ttl time.Duration) error {
	now := time.Now()
	m.mu.Lock()
	defer m.mu.Unlock()
	if now.After(m.nextSweep) {
		for k, it := range m.items {
			if !now.Before(it.expires) {
				delete(m.items, k)
			}
		}
		m.nextSweep = now.Add(sweepEvery)
	}
	m.items[id] = memItem{data: append([]byte(nil), data...), expires: now.Add(ttl)}
	return nil
}

// Delete implements Store.
func (m *MemoryStore) Delete(_ context.Context, id string) error {
	m.mu.Lock()
	delete(m.items, id)
	m.mu.Unlock()
	return nil
}

// Len returns how many sessions the store holds, expired ones not yet
// removed included.
func (m *MemoryStore) Len() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.items)
}
