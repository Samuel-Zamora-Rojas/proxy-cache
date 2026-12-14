// Package ratelimit implementa limitación de tasa por IP con el algoritmo token bucket.
package ratelimit

import (
	"sync"
	"time"
)

type bucket struct {
	tokens float64
	last   time.Time
}

// Limiter permite `rate` peticiones por segundo por IP, con ráfagas de hasta `burst`.
type Limiter struct {
	mu          sync.Mutex
	rate, burst float64
	b           map[string]*bucket
}

// New devuelve nil si rate <= 0 (limitación desactivada). Un *Limiter nil permite todo.
func New(rate, burst float64) *Limiter {
	if rate <= 0 {
		return nil
	}
	if burst < 1 {
		burst = rate
	}
	l := &Limiter{rate: rate, burst: burst, b: make(map[string]*bucket)}
	go l.janitor()
	return l
}

func (l *Limiter) Allow(ip string) bool {
	if l == nil {
		return true
	}
	now := time.Now()
	l.mu.Lock()
	defer l.mu.Unlock()
	bk, ok := l.b[ip]
	if !ok {
		bk = &bucket{tokens: l.burst, last: now}
		l.b[ip] = bk
	}
	bk.tokens += now.Sub(bk.last).Seconds() * l.rate
	if bk.tokens > l.burst {
		bk.tokens = l.burst
	}
	bk.last = now
	if bk.tokens < 1 {
		return false
	}
	bk.tokens--
	return true
}

// janitor elimina buckets inactivos para que el mapa no crezca sin límite.
func (l *Limiter) janitor() {
	for range time.Tick(time.Minute) {
		l.mu.Lock()
		for ip, bk := range l.b {
			if time.Since(bk.last) > 5*time.Minute {
				delete(l.b, ip)
			}
		}
		l.mu.Unlock()
	}
}
