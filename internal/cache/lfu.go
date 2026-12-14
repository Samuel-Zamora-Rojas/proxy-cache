package cache

import (
	"container/heap"
	"sync"
)

type lfuItem struct {
	key  string
	e    *Entry
	size int64
	freq uint64
	tick uint64 // último acceso; desempata entre igual frecuencia (sale el más antiguo)
	idx  int
}

type lfuHeap []*lfuItem

func (h lfuHeap) Len() int { return len(h) }
func (h lfuHeap) Less(i, j int) bool {
	if h[i].freq != h[j].freq {
		return h[i].freq < h[j].freq
	}
	return h[i].tick < h[j].tick
}
func (h lfuHeap) Swap(i, j int) {
	h[i], h[j] = h[j], h[i]
	h[i].idx, h[j].idx = i, j
}
func (h *lfuHeap) Push(x any) {
	it := x.(*lfuItem)
	it.idx = len(*h)
	*h = append(*h, it)
}
func (h *lfuHeap) Pop() any {
	old := *h
	n := len(old)
	it := old[n-1]
	old[n-1] = nil
	*h = old[:n-1]
	return it
}

// LFU descarta el elemento con menos accesos acumulados (min-heap por frecuencia).
// Get y Set cuestan O(log n). Una entrada nueva entra con frecuencia 1, así que si la
// caché está llena de objetos populares puede salir enseguida: es el comportamiento
// clásico de LFU y parte de lo que se analiza en el informe.
type LFU struct {
	mu        sync.Mutex
	cap, used int64
	m         map[string]*lfuItem
	h         lfuHeap
	clock     uint64
	evictions uint64
}

func newLFU(capacity int64) *LFU {
	return &LFU{cap: capacity, m: make(map[string]*lfuItem)}
}

func (c *LFU) Get(key string) (*Entry, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	it, ok := c.m[key]
	if !ok {
		return nil, false
	}
	c.clock++
	it.freq++
	it.tick = c.clock
	heap.Fix(&c.h, it.idx)
	return it.e, true
}

func (c *LFU) Set(key string, e *Entry) {
	size := e.Size()
	c.mu.Lock()
	defer c.mu.Unlock()
	if size > c.cap {
		return
	}
	c.clock++
	if it, ok := c.m[key]; ok {
		c.used += size - it.size
		it.e, it.size, it.tick = e, size, c.clock
		heap.Fix(&c.h, it.idx)
	} else {
		it := &lfuItem{key: key, e: e, size: size, freq: 1, tick: c.clock}
		c.m[key] = it
		heap.Push(&c.h, it)
		c.used += size
	}
	for c.used > c.cap {
		it := heap.Pop(&c.h).(*lfuItem)
		delete(c.m, it.key)
		c.used -= it.size
		c.evictions++
	}
}

func (c *LFU) Stats() Stats {
	c.mu.Lock()
	defer c.mu.Unlock()
	return Stats{Entries: len(c.m), Bytes: c.used, Capacity: c.cap, Evictions: c.evictions}
}
