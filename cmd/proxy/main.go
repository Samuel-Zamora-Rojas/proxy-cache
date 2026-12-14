// Proxy HTTP con caché concurrente sobre sockets TCP.
// Una goroutine por conexión, keep-alive, caché LRU/LFU configurable,
// rate limiting por IP, filtrado básico y stale-if-error (RFC 9111).
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	_ "net/http/pprof" // expone /debug/pprof/ en el puerto de métricas
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"proxycache/internal/cache"
	"proxycache/internal/ratelimit"
)

type config struct {
	listen, metrics, origin, policy string
	sizeMB                          float64
	shards                          int
	defaultTTL, staleIfError        time.Duration
	rate                            float64
	blocked                         []string
	maxObject                       int64
}

func envStr(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}
func envFloat(k string, d float64) float64 {
	if v, err := strconv.ParseFloat(os.Getenv(k), 64); err == nil {
		return v
	}
	return d
}
func envDur(k string, d time.Duration) time.Duration {
	if v, err := time.ParseDuration(os.Getenv(k)); err == nil {
		return v
	}
	return d
}

func loadConfig() config {
	c := config{
		listen:       envStr("LISTEN_ADDR", ":8080"),
		metrics:      envStr("METRICS_ADDR", ":9090"),
		origin:       strings.TrimRight(envStr("ORIGIN", ""), "/"),
		policy:       envStr("CACHE_POLICY", "lru"),
		sizeMB:       envFloat("CACHE_SIZE_MB", 64),
		shards:       int(envFloat("CACHE_SHARDS", 1)),
		defaultTTL:   envDur("DEFAULT_TTL", 300*time.Second),
		staleIfError: envDur("STALE_IF_ERROR", 300*time.Second),
		rate:         envFloat("RATE_LIMIT", 0),
		maxObject:    int64(envFloat("MAX_OBJECT_MB", 8) * 1024 * 1024),
	}
	for _, p := range strings.Split(os.Getenv("BLOCKED_PATHS"), ",") {
		if p = strings.TrimSpace(p); p != "" {
			c.blocked = append(c.blocked, p)
		}
	}
	return c
}

type metrics struct {
	requests, hits, misses, stale, revalidated, bypass atomic.Uint64
	rateLimited, blocked, originErrors, evictionsBase  atomic.Uint64
}

type proxy struct {
	cfg     config
	cache   cache.Cache
	client  *http.Client
	limiter *ratelimit.Limiter
	m       metrics
}

func main() {
	cfg := loadConfig()
	c, err := cache.New(cfg.policy, int64(cfg.sizeMB*1024*1024), cfg.shards)
	if err != nil {
		log.Fatal(err)
	}
	p := &proxy{
		cfg:     cfg,
		cache:   c,
		limiter: ratelimit.New(cfg.rate, cfg.rate*2),
		client: &http.Client{
			Timeout: 15 * time.Second,
			// No seguir redirecciones: el proxy las reenvía tal cual al cliente.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
			Transport: &http.Transport{
				MaxIdleConns:          4096,
				MaxIdleConnsPerHost:   2048,
				IdleConnTimeout:       90 * time.Second,
				DisableCompression:    true, // el proxy guarda la representación tal como la envía el origen
				ResponseHeaderTimeout: 10 * time.Second,
			},
		},
	}
	go p.serveMetrics()

	ln, err := net.Listen("tcp", cfg.listen)
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("proxy en %s | origen=%q política=%s caché=%.0fMB shards=%d ttl=%s rate=%.0f/s",
		cfg.listen, cfg.origin, cfg.policy, cfg.sizeMB, cfg.shards, cfg.defaultTTL, cfg.rate)
	for {
		conn, err := ln.Accept()
		if err != nil {
			time.Sleep(5 * time.Millisecond) // p. ej. EMFILE: sin descriptores libres
			continue
		}
		go p.serveConn(conn)
	}
}

var hopByHop = []string{"Connection", "Keep-Alive", "Proxy-Authenticate", "Proxy-Authorization",
	"Te", "Trailer", "Transfer-Encoding", "Upgrade", "Proxy-Connection"}

func stripHopByHop(h http.Header) {
	for _, k := range hopByHop {
		h.Del(k)
	}
}

func (p *proxy) serveConn(conn net.Conn) {
	defer conn.Close()
	br := bufio.NewReaderSize(conn, 4096)
	bw := bufio.NewWriterSize(conn, 64*1024)
	ip, _, _ := net.SplitHostPort(conn.RemoteAddr().String())
	for {
		conn.SetReadDeadline(time.Now().Add(60 * time.Second))
		req, err := http.ReadRequest(br)
		if err != nil {
			var ne net.Error
			if !errors.Is(err, io.EOF) && !(errors.As(err, &ne) && ne.Timeout()) {
				writeSimple(bw, nil, http.StatusBadRequest, "petición malformada", true)
				bw.Flush()
			}
			return
		}
		keep := p.handle(req, bw, ip)
		if err := bw.Flush(); err != nil || !keep {
			return
		}
	}
}

func (p *proxy) handle(req *http.Request, bw *bufio.Writer, ip string) bool {
	p.m.requests.Add(1)
	keep := !req.Close

	if !p.limiter.Allow(ip) {
		p.m.rateLimited.Add(1)
		writeSimple(bw, req, http.StatusTooManyRequests, "límite de peticiones excedido", !keep)
		return keep
	}
	if req.Method != http.MethodGet {
		p.m.blocked.Add(1)
		writeSimple(bw, req, http.StatusMethodNotAllowed, "solo se permite GET", true)
		return false
	}
	if p.isBlocked(req.URL.Path) {
		p.m.blocked.Add(1)
		writeSimple(bw, req, http.StatusForbidden, "ruta bloqueada", !keep)
		return keep
	}
	target, ok := p.targetURL(req)
	if !ok {
		writeSimple(bw, req, http.StatusBadRequest, "sin destino: define ORIGIN o usa URI absoluta", true)
		return false
	}

	key := target
	clientNoCache := strings.Contains(strings.ToLower(req.Header.Get("Cache-Control")), "no-cache")
	var stale *cache.Entry
	if clientNoCache {
		p.m.bypass.Add(1)
	} else if e, ok := p.cache.Get(key); ok {
		age := time.Since(e.Stored)
		if age < e.TTL {
			p.m.hits.Add(1)
			writeResponse(bw, req, e.Status, e.Header, e.Body, "HIT", age, !keep)
			return keep
		}
		stale = e // vencida: se intenta revalidar
	}

	resp, body, err := p.fetch(target, req, stale)
	if err != nil || resp.StatusCode >= 500 {
		if stale != nil && time.Since(stale.Stored) < stale.TTL+p.cfg.staleIfError {
			p.m.stale.Add(1)
			if err != nil {
				p.m.originErrors.Add(1)
			}
			writeResponse(bw, req, stale.Status, stale.Header, stale.Body, "STALE", time.Since(stale.Stored), !keep)
			return keep
		}
		p.m.originErrors.Add(1)
		if err != nil {
			writeSimple(bw, req, http.StatusBadGateway, "origen no disponible", !keep)
			return keep
		}
	}

	if resp.StatusCode == http.StatusNotModified && stale != nil {
		fresh := *stale
		fresh.Stored = time.Now()
		if ttl, ok := p.freshness(resp.Header); ok {
			fresh.TTL = ttl
		}
		p.cache.Set(key, &fresh)
		p.m.revalidated.Add(1)
		writeResponse(bw, req, fresh.Status, fresh.Header, fresh.Body, "REVALIDATED", 0, !keep)
		return keep
	}

	p.m.misses.Add(1)
	hdr := resp.Header.Clone()
	stripHopByHop(hdr)
	if ttl, ok := p.freshness(resp.Header); ok && resp.StatusCode == http.StatusOK && int64(len(body)) <= p.cfg.maxObject {
		p.cache.Set(key, &cache.Entry{
			Status: resp.StatusCode, Header: hdr, Body: body, Stored: time.Now(), TTL: ttl,
			ETag: resp.Header.Get("ETag"), LastMod: resp.Header.Get("Last-Modified"),
		})
	}
	writeResponse(bw, req, resp.StatusCode, hdr, body, "MISS", 0, !keep)
	return keep
}

func (p *proxy) isBlocked(path string) bool {
	if strings.Contains(path, "..") {
		return true
	}
	for _, b := range p.cfg.blocked {
		if strings.HasPrefix(path, b) {
			return true
		}
	}
	return false
}

// Con ORIGIN definido actúa como proxy inverso (solo usa la ruta de la petición);
// sin ORIGIN actúa como proxy de reenvío y exige URI absoluta.
func (p *proxy) targetURL(req *http.Request) (string, bool) {
	if p.cfg.origin != "" {
		return p.cfg.origin + req.URL.RequestURI(), true
	}
	if req.URL.IsAbs() {
		return req.URL.String(), true
	}
	return "", false
}

func (p *proxy) fetch(target string, in *http.Request, stale *cache.Entry) (*http.Response, []byte, error) {
	out, err := http.NewRequest(http.MethodGet, target, nil)
	if err != nil {
		return nil, nil, err
	}
	out.Header = in.Header.Clone()
	stripHopByHop(out.Header)
	out.Header.Del("Accept-Encoding")
	if ip, _, err := net.SplitHostPort(in.RemoteAddr); err == nil {
		out.Header.Add("X-Forwarded-For", ip)
	}
	if stale != nil {
		if stale.ETag != "" {
			out.Header.Set("If-None-Match", stale.ETag)
		} else if stale.LastMod != "" {
			out.Header.Set("If-Modified-Since", stale.LastMod)
		}
	}
	resp, err := p.client.Do(out)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, nil, err
	}
	return resp, body, nil
}

// freshness decide si una respuesta es almacenable y por cuánto tiempo (RFC 9111).
func (p *proxy) freshness(h http.Header) (time.Duration, bool) {
	if h.Get("Set-Cookie") != "" || strings.TrimSpace(h.Get("Vary")) == "*" {
		return 0, false
	}
	var maxAge, sMaxAge = -1, -1
	for _, part := range strings.Split(h.Get("Cache-Control"), ",") {
		k, v, _ := strings.Cut(strings.ToLower(strings.TrimSpace(part)), "=")
		switch k {
		case "no-store", "private", "no-cache":
			return 0, false
		case "max-age":
			if n, err := strconv.Atoi(strings.Trim(v, `"`)); err == nil {
				maxAge = n
			}
		case "s-maxage":
			if n, err := strconv.Atoi(strings.Trim(v, `"`)); err == nil {
				sMaxAge = n
			}
		}
	}
	switch {
	case sMaxAge >= 0: // s-maxage manda en cachés compartidas
		return time.Duration(sMaxAge) * time.Second, sMaxAge > 0
	case maxAge >= 0:
		return time.Duration(maxAge) * time.Second, maxAge > 0
	}
	return p.cfg.defaultTTL, p.cfg.defaultTTL > 0 // frescura heurística
}

func writeResponse(bw *bufio.Writer, req *http.Request, status int, hdr http.Header, body []byte, xcache string, age time.Duration, closeConn bool) {
	h := hdr.Clone()
	h.Set("X-Cache", xcache)
	if age > 0 {
		h.Set("Age", strconv.Itoa(int(age.Seconds())))
	}
	r := &http.Response{
		StatusCode: status, ProtoMajor: 1, ProtoMinor: 1, Header: h,
		Body: io.NopCloser(bytes.NewReader(body)), ContentLength: int64(len(body)),
		Close: closeConn, Request: req,
	}
	r.Write(bw)
}

func writeSimple(bw *bufio.Writer, req *http.Request, status int, msg string, closeConn bool) {
	h := http.Header{"Content-Type": {"text/plain; charset=utf-8"}}
	writeResponse(bw, req, status, h, []byte(msg+"\n"), "NONE", 0, closeConn)
}

type snapshot struct {
	Policy          string  `json:"policy"`
	Shards          int     `json:"shards"`
	Requests        uint64  `json:"requests"`
	Hits            uint64  `json:"hits"`
	Misses          uint64  `json:"misses"`
	Stale           uint64  `json:"stale"`
	Revalidated     uint64  `json:"revalidated"`
	Bypass          uint64  `json:"bypass"`
	RateLimited     uint64  `json:"rate_limited"`
	Blocked         uint64  `json:"blocked"`
	OriginErrors    uint64  `json:"origin_errors"`
	Entries         int     `json:"cache_entries"`
	CacheMB         float64 `json:"cache_mb"`
	CapacityMB      float64 `json:"cache_capacity_mb"`
	Evictions       uint64  `json:"evictions"`
	HeapAllocMB     float64 `json:"heap_alloc_mb"`
	SysMB           float64 `json:"sys_mb"`
	NumGC           uint32  `json:"num_gc"`
	GCPauseTotalMS  float64 `json:"gc_pause_total_ms"`
	Goroutines      int     `json:"goroutines"`
}

func (p *proxy) snapshot() snapshot {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	st := p.cache.Stats()
	return snapshot{
		Policy: p.cfg.policy, Shards: p.cfg.shards,
		Requests: p.m.requests.Load(), Hits: p.m.hits.Load(), Misses: p.m.misses.Load(),
		Stale: p.m.stale.Load(), Revalidated: p.m.revalidated.Load(), Bypass: p.m.bypass.Load(),
		RateLimited: p.m.rateLimited.Load(), Blocked: p.m.blocked.Load(), OriginErrors: p.m.originErrors.Load(),
		Entries: st.Entries, CacheMB: float64(st.Bytes) / 1048576, CapacityMB: float64(st.Capacity) / 1048576,
		Evictions: st.Evictions - p.m.evictionsBase.Load(),
		HeapAllocMB: float64(ms.HeapAlloc) / 1048576, SysMB: float64(ms.Sys) / 1048576,
		NumGC: ms.NumGC, GCPauseTotalMS: float64(ms.PauseTotalNs) / 1e6, Goroutines: runtime.NumGoroutine(),
	}
}

// Puerto de métricas: /metrics (JSON), /reset (POST, pone contadores en 0 sin vaciar la caché),
// /healthz y /debug/pprof/ (perfilado de CPU, heap y goroutines).
func (p *proxy) serveMetrics() {
	http.HandleFunc("/metrics", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(p.snapshot())
	})
	http.HandleFunc("/reset", func(w http.ResponseWriter, r *http.Request) {
		for _, c := range []*atomic.Uint64{&p.m.requests, &p.m.hits, &p.m.misses, &p.m.stale,
			&p.m.revalidated, &p.m.bypass, &p.m.rateLimited, &p.m.blocked, &p.m.originErrors} {
			c.Store(0)
		}
		p.m.evictionsBase.Store(p.cache.Stats().Evictions)
		w.Write([]byte("ok\n"))
	})
	http.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("ok\n")) })
	log.Fatal(http.ListenAndServe(p.cfg.metrics, nil))
}
