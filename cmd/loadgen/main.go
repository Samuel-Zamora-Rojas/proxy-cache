// Generador de carga con distribución Zipf y keep-alive.
// Modo load: calienta, reinicia contadores del proxy, mide y emite UNA línea JSON en stdout.
// Modo probe: consulta los recursos más y menos populares (para la prueba de disponibilidad).
// Los mensajes de log van a stderr para que stdout quede limpio para el orquestador.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"math"
	"math/rand"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"time"
)

type zipf struct{ cdf []float64 }

// newZipf: P(rango k) ∝ 1/k^alpha, válido para cualquier alpha > 0
// (math/rand.Zipf exige alpha > 1; en tráfico web real suele estar entre 0.6 y 1.0).
func newZipf(n int, alpha float64) *zipf {
	cdf := make([]float64, n)
	sum := 0.0
	for k := 1; k <= n; k++ {
		sum += 1 / math.Pow(float64(k), alpha)
		cdf[k-1] = sum
	}
	for i := range cdf {
		cdf[i] /= sum
	}
	return &zipf{cdf}
}

func (z *zipf) next(r *rand.Rand) int {
	i := sort.SearchFloat64s(z.cdf, r.Float64())
	if i >= len(z.cdf) {
		i = len(z.cdf) - 1
	}
	return i
}

func urlFor(target string, i int) string { return fmt.Sprintf("%s/files/obj_%05d.bin", target, i) }

type phaseResult struct {
	lat  []time.Duration
	errs int
	n    int
	byt  int64
}

func runPhase(c *http.Client, target string, clients int, dur time.Duration, z *zipf, seed int64) phaseResult {
	res := make([]phaseResult, clients)
	var wg sync.WaitGroup
	end := time.Now().Add(dur)
	for g := 0; g < clients; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			r := rand.New(rand.NewSource(seed + int64(g)))
			pr := &res[g]
			for time.Now().Before(end) {
				u := urlFor(target, z.next(r))
				t0 := time.Now()
				resp, err := c.Get(u)
				if err == nil {
					var n int64
					n, err = io.Copy(io.Discard, resp.Body)
					resp.Body.Close()
					pr.byt += n
					if err == nil && resp.StatusCode != http.StatusOK {
						err = fmt.Errorf("status %d", resp.StatusCode)
					}
				}
				pr.n++
				if err != nil {
					pr.errs++
					continue
				}
				pr.lat = append(pr.lat, time.Since(t0))
			}
		}(g)
	}
	wg.Wait()
	var all phaseResult
	for _, r := range res {
		all.lat = append(all.lat, r.lat...)
		all.errs += r.errs
		all.n += r.n
		all.byt += r.byt
	}
	return all
}

func pct(sorted []time.Duration, q float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	i := int(math.Ceil(q*float64(len(sorted)))) - 1
	if i < 0 {
		i = 0
	}
	return float64(sorted[i]) / float64(time.Millisecond)
}

func getJSON(url string) (map[string]any, error) {
	resp, err := http.Get(url)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var m map[string]any
	return m, json.NewDecoder(resp.Body).Decode(&m)
}

func waitHealthy(metrics string) {
	for i := 0; i < 60; i++ {
		if resp, err := http.Get(metrics + "/healthz"); err == nil {
			resp.Body.Close()
			return
		}
		time.Sleep(500 * time.Millisecond)
	}
	log.Fatal("el proxy no respondió en /healthz tras 30 s")
}

func main() {
	target := flag.String("target", "http://localhost:8080", "URL del proxy")
	metrics := flag.String("metrics", "http://localhost:9090", "URL de métricas del proxy")
	clients := flag.Int("clients", 10, "clientes concurrentes")
	duration := flag.Duration("duration", 30*time.Second, "duración de la medición")
	warmup := flag.Duration("warmup", 15*time.Second, "calentamiento (no se mide)")
	files := flag.Int("files", 2000, "cantidad de archivos en el origen")
	alpha := flag.Float64("alpha", 0.9, "exponente de la distribución Zipf")
	seed := flag.Int64("seed", 42, "semilla aleatoria")
	mode := flag.String("mode", "load", "load | probe")
	probeK := flag.Int("probe-k", 100, "probe: cuántos recursos populares y cuántos poco populares consultar")
	flag.Parse()
	log.SetOutput(os.Stderr)
	waitHealthy(*metrics)

	tr := &http.Transport{
		MaxIdleConns: *clients * 2, MaxIdleConnsPerHost: *clients * 2, MaxConnsPerHost: *clients,
		DisableCompression: true, IdleConnTimeout: 90 * time.Second,
	}
	client := &http.Client{Transport: tr, Timeout: 30 * time.Second}

	if *mode == "probe" {
		probe(client, *target, *files, *probeK)
		return
	}

	z := newZipf(*files, *alpha)
	if *warmup > 0 {
		log.Printf("calentamiento %s con %d clientes...", *warmup, *clients)
		runPhase(client, *target, *clients, *warmup, z, *seed+1000)
	}
	if resp, err := http.Post(*metrics+"/reset", "text/plain", nil); err == nil {
		resp.Body.Close()
	}
	log.Printf("midiendo %s con %d clientes...", *duration, *clients)
	t0 := time.Now()
	pr := runPhase(client, *target, *clients, *duration, z, *seed)
	elapsed := time.Since(t0).Seconds()

	sort.Slice(pr.lat, func(i, j int) bool { return pr.lat[i] < pr.lat[j] })
	var sum time.Duration
	for _, d := range pr.lat {
		sum += d
	}
	avg := 0.0
	if len(pr.lat) > 0 {
		avg = float64(sum) / float64(len(pr.lat)) / float64(time.Millisecond)
	}
	px, _ := getJSON(*metrics + "/metrics")
	out := map[string]any{
		"clients": *clients, "duration_s": elapsed, "requests": pr.n, "errors": pr.errs,
		"throughput_rps": float64(pr.n-pr.errs) / elapsed, "mb_per_s": float64(pr.byt) / 1048576 / elapsed,
		"avg_ms": avg, "p50_ms": pct(pr.lat, 0.50), "p95_ms": pct(pr.lat, 0.95), "p99_ms": pct(pr.lat, 0.99),
		"max_ms": pct(pr.lat, 1.0), "alpha": *alpha, "files": *files, "proxy": px,
	}
	if px != nil {
		h, _ := px["hits"].(float64)
		m, _ := px["misses"].(float64)
		s, _ := px["stale"].(float64)
		rv, _ := px["revalidated"].(float64)
		if tot := h + m + s + rv; tot > 0 {
			out["hit_ratio"] = h / tot
		}
	}
	json.NewEncoder(os.Stdout).Encode(out)
}

// probe consulta secuencialmente los K recursos más populares y los K menos populares
// y cuenta códigos de estado y valores de X-Cache. Con el origen caído, los populares
// deberían salir STALE (200) y los nunca cacheados fallar con 502.
func probe(c *http.Client, target string, files, k int) {
	group := func(from, to int) map[string]any {
		status, xc := map[string]int{}, map[string]int{}
		for i := from; i < to; i++ {
			resp, err := c.Get(urlFor(target, i))
			if err != nil {
				status["error"]++
				continue
			}
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			status[fmt.Sprint(resp.StatusCode)]++
			xc[strings.ToUpper(resp.Header.Get("X-Cache"))]++
		}
		return map[string]any{"status": status, "x_cache": xc}
	}
	json.NewEncoder(os.Stdout).Encode(map[string]any{
		"top": group(0, k), "tail": group(files-k, files),
	})
}
