package session

import (
	"container/heap"
	"context"
	"sync"
	"time"
)

const expirePerCall = 8

// MemoryStore keeps sessions in this process. They are lost on restart and
// not shared between instances; use a shared store for more than one.
type MemoryStore struct {
	mu    sync.Mutex
	items map[string]*memItem
	queue expiryQueue
}

type memItem struct {
	id      string
	data    []byte
	expires time.Time
	index   int
}

type expiryQueue []*memItem

// NewMemoryStore returns an empty MemoryStore. Expired sessions are removed
// a few at a time as the store is used; it starts no goroutine.
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{items: map[string]*memItem{}}
}

// Get implements Store.
func (m *MemoryStore) Get(_ context.Context, id string) ([]byte, error) {
	return append([]byte(nil), m.peek(id)...), nil
}

// peek is Get without the copy: the data stored is never changed, only
// replaced, and the caller must not change it either.
func (m *MemoryStore) peek(id string) []byte {
	now := time.Now()
	m.mu.Lock()
	defer m.mu.Unlock()
	m.expire(now)
	it, ok := m.items[id]
	if !ok {
		return nil
	}
	if !now.Before(it.expires) {
		m.remove(it)
		return nil
	}
	return it.data
}

// Set implements Store.
func (m *MemoryStore) Set(_ context.Context, id string, data []byte, ttl time.Duration) error {
	now := time.Now()
	data = append([]byte(nil), data...)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.expire(now)
	if it, ok := m.items[id]; ok {
		it.data, it.expires = data, now.Add(ttl)
		heap.Fix(&m.queue, it.index)
		return nil
	}
	it := &memItem{id: id, data: data, expires: now.Add(ttl)}
	m.items[id] = it
	heap.Push(&m.queue, it)
	return nil
}

// Update implements Store.
func (m *MemoryStore) Update(_ context.Context, id string, data []byte, ttl time.Duration) (bool, error) {
	now := time.Now()
	data = append([]byte(nil), data...)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.expire(now)
	it, ok := m.items[id]
	if !ok {
		return false, nil
	}
	if !now.Before(it.expires) {
		m.remove(it)
		return false, nil
	}
	it.data, it.expires = data, now.Add(ttl)
	heap.Fix(&m.queue, it.index)
	return true, nil
}

// Delete implements Store.
func (m *MemoryStore) Delete(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if it, ok := m.items[id]; ok {
		m.remove(it)
	}
	return nil
}

// Len returns how many sessions the store holds, expired ones not yet
// removed included.
func (m *MemoryStore) Len() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.items)
}

func (m *MemoryStore) expire(now time.Time) {
	for range expirePerCall {
		if len(m.queue) == 0 || now.Before(m.queue[0].expires) {
			return
		}
		m.remove(m.queue[0])
	}
}

func (m *MemoryStore) remove(it *memItem) {
	heap.Remove(&m.queue, it.index)
	delete(m.items, it.id)
}

func (q expiryQueue) Len() int { return len(q) }

func (q expiryQueue) Less(i, j int) bool { return q[i].expires.Before(q[j].expires) }

func (q expiryQueue) Swap(i, j int) {
	q[i], q[j] = q[j], q[i]
	q[i].index, q[j].index = i, j
}

func (q *expiryQueue) Push(x any) {
	it := x.(*memItem)
	it.index = len(*q)
	*q = append(*q, it)
}

func (q *expiryQueue) Pop() any {
	old := *q
	it := old[len(old)-1]
	old[len(old)-1] = nil
	*q = old[:len(old)-1]
	return it
}
