package cache

import (
	"fmt"
	"sync"
	"testing"
)

func entry(n int) *Entry { return &Entry{Body: make([]byte, n)} }

// Cada entrada de 1000 bytes ocupa 1512 con la sobrecarga; capacidad para 3.
const capacity3 = 3 * (1000 + 512)

func TestLRUEvictsLeastRecentlyUsed(t *testing.T) {
	c := newLRU(capacity3)
	c.Set("a", entry(1000))
	c.Set("b", entry(1000))
	c.Set("c", entry(1000))
	c.Get("a") // a pasa a ser la más reciente; b queda como la menos reciente
	c.Set("d", entry(1000))
	if _, ok := c.Get("b"); ok {
		t.Fatal("b debía haber sido desalojada")
	}
	for _, k := range []string{"a", "c", "d"} {
		if _, ok := c.Get(k); !ok {
			t.Fatalf("%s debía seguir en caché", k)
		}
	}
}

func TestLFUEvictsLeastFrequentlyUsed(t *testing.T) {
	c := newLFU(capacity3)
	c.Set("a", entry(1000))
	c.Set("b", entry(1000))
	c.Set("c", entry(1000))
	for i := 0; i < 5; i++ {
		c.Get("a")
		c.Get("c")
	}
	c.Set("d", entry(1000)) // b (1 acceso) es la menos frecuente
	if _, ok := c.Get("b"); ok {
		t.Fatal("b debía haber sido desalojada")
	}
	if _, ok := c.Get("a"); !ok {
		t.Fatal("a es popular y debía quedarse")
	}
}

func TestCapacityNeverExceeded(t *testing.T) {
	for _, p := range []string{"lru", "lfu"} {
		c, _ := New(p, 50_000, 4)
		for i := 0; i < 500; i++ {
			c.Set(fmt.Sprint(i), entry(3000))
		}
		if st := c.Stats(); st.Bytes > st.Capacity {
			t.Fatalf("%s: %d bytes > capacidad %d", p, st.Bytes, st.Capacity)
		}
	}
}

func TestConcurrentAccess(t *testing.T) { // correr con: go test -race ./...
	for _, p := range []string{"lru", "lfu"} {
		c, _ := New(p, 200_000, 8)
		var wg sync.WaitGroup
		for g := 0; g < 16; g++ {
			wg.Add(1)
			go func(g int) {
				defer wg.Done()
				for i := 0; i < 2000; i++ {
					k := fmt.Sprint((g*7 + i) % 300)
					if _, ok := c.Get(k); !ok {
						c.Set(k, entry(2000))
					}
				}
			}(g)
		}
		wg.Wait()
	}
}

func TestOversizedObjectIgnored(t *testing.T) {
	c := newLRU(1000)
	c.Set("big", entry(5000))
	if _, ok := c.Get("big"); ok {
		t.Fatal("un objeto mayor que la caché no debe almacenarse")
	}
}
