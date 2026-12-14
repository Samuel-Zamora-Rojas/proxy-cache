package cache

import (
	"container/list"
	"sync"
)

type lruItem struct {
	key  string
	e    *Entry
	size int64
}

// LRU descarta el elemento que lleva más tiempo sin usarse.
// Lista doblemente enlazada + map: Get y Set en O(1).
// Usa sync.Mutex (no RWMutex) porque hasta un Get modifica la lista.
type LRU struct {
	mu        sync.Mutex
	cap, used int64
	ll        *list.List
	m         map[string]*list.Element
	evictions uint64
}

func newLRU(capacity int64) *LRU {
	return &LRU{cap: capacity, ll: list.New(), m: make(map[string]*list.Element)}
}

func (c *LRU) Get(key string) (*Entry, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.m[key]
	if !ok {
		return nil, false
	}
	c.ll.MoveToFront(el)
	return el.Value.(*lruItem).e, true
}

func (c *LRU) Set(key string, e *Entry) {
	size := e.Size()
	c.mu.Lock()
	defer c.mu.Unlock()
	if size > c.cap {
		return // el objeto no cabe ni vacía
	}
	if el, ok := c.m[key]; ok {
		it := el.Value.(*lruItem)
		c.used += size - it.size
		it.e, it.size = e, size
		c.ll.MoveToFront(el)
	} else {
		c.m[key] = c.ll.PushFront(&lruItem{key: key, e: e, size: size})
		c.used += size
	}
	for c.used > c.cap {
		back := c.ll.Back()
		it := back.Value.(*lruItem)
		c.ll.Remove(back)
		delete(c.m, it.key)
		c.used -= it.size
		c.evictions++
	}
}

func (c *LRU) Stats() Stats {
	c.mu.Lock()
	defer c.mu.Unlock()
	return Stats{Entries: len(c.m), Bytes: c.used, Capacity: c.cap, Evictions: c.evictions}
}
