// Package cache implementa la caché del proxy: interfaz común, políticas LRU y LFU
// con límite en bytes, y un envoltorio con particionado (sharding) de locks.
package cache

import (
	"fmt"
	"hash/fnv"
	"net/http"
	"time"
)

// Entry es una respuesta almacenada. Se trata como inmutable una vez guardada.
type Entry struct {
	Status  int
	Header  http.Header
	Body    []byte
	Stored  time.Time
	TTL     time.Duration
	ETag    string
	LastMod string
}

// Size aproxima los bytes que ocupa la entrada (cuerpo + sobrecarga fija de metadatos).
func (e *Entry) Size() int64 { return int64(len(e.Body)) + 512 }

// Stats resume el estado de la caché.
type Stats struct {
	Entries   int
	Bytes     int64
	Capacity  int64
	Evictions uint64
}

// Cache es la interfaz que implementan todas las políticas.
type Cache interface {
	Get(key string) (*Entry, bool)
	Set(key string, e *Entry)
	Stats() Stats
}

// New crea una caché según la política: "none", "lru" o "lfu".
// shards > 1 divide la caché en particiones independientes, cada una con su propio lock.
func New(policy string, capacityBytes int64, shards int) (Cache, error) {
	if shards < 1 {
		shards = 1
	}
	var mk func(cap int64) Cache
	switch policy {
	case "none":
		return noCache{}, nil
	case "lru":
		mk = func(c int64) Cache { return newLRU(c) }
	case "lfu":
		mk = func(c int64) Cache { return newLFU(c) }
	default:
		return nil, fmt.Errorf("política desconocida %q (usa none, lru o lfu)", policy)
	}
	if shards == 1 {
		return mk(capacityBytes), nil
	}
	s := &Sharded{shards: make([]Cache, shards)}
	for i := range s.shards {
		s.shards[i] = mk(capacityBytes / int64(shards))
	}
	return s, nil
}

type noCache struct{}

func (noCache) Get(string) (*Entry, bool) { return nil, false }
func (noCache) Set(string, *Entry)        {}
func (noCache) Stats() Stats              { return Stats{} }

// Sharded reparte las claves entre N cachés independientes por hash,
// reduciendo la contención sobre un único mutex.
type Sharded struct{ shards []Cache }

func (s *Sharded) pick(key string) Cache {
	h := fnv.New32a()
	h.Write([]byte(key))
	return s.shards[h.Sum32()%uint32(len(s.shards))]
}

func (s *Sharded) Get(key string) (*Entry, bool) { return s.pick(key).Get(key) }
func (s *Sharded) Set(key string, e *Entry)      { s.pick(key).Set(key, e) }
func (s *Sharded) Stats() Stats {
	var t Stats
	for _, c := range s.shards {
		st := c.Stats()
		t.Entries += st.Entries
		t.Bytes += st.Bytes
		t.Capacity += st.Capacity
		t.Evictions += st.Evictions
	}
	return t
}
