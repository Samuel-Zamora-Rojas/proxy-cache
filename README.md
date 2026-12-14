# Proxy HTTP con caché concurrente (Go)

Proyecto de investigación — BISOF 18 Sistemas Operativos II, Universidad Latina de Costa Rica.
Proxy HTTP sobre **sockets TCP** con atención concurrente (una goroutine por conexión), caché
**LRU/LFU** configurable, **rate limiting** por IP, filtrado básico y **stale-if-error** (RFC 9111),
desplegado con Docker y evaluado con pruebas de carga reproducibles.

## Arquitectura

```
cliente(s) ──TCP──▶ [ listener ] ─▶ goroutine por conexión
                                        │ rate limit (token bucket) → filtro (método, ruta)
                                        ▼
                                  caché (none | LRU | LFU, N shards)
                                   HIT ──▶ responde
                                   MISS/vencida ─▶ origen (Nginx) ─▶ guarda y responde
                                   origen caído ─▶ STALE (si hay copia) o 502
:9090  /metrics  /reset  /healthz  /debug/pprof/
```

| Componente | Archivo |
|---|---|
| Proxy (listener, flujo de petición, RFC 9111 básico) | `cmd/proxy/main.go` |
| Caché LRU, LFU y particionada | `internal/cache/` |
| Token bucket por IP | `internal/ratelimit/` |
| Generador de carga Zipf | `cmd/loadgen/main.go` |
| Orquestador, disponibilidad, análisis | `scripts/` |

## Requisitos
Docker + Docker Compose v2, Python 3 con `pandas` y `matplotlib` (para el análisis). Go 1.22+ solo si quieres correr tests o el modo local.

## Demo rápida

```bash
python3 scripts/gen_content.py --files 2000          # crea origin/files (~300 MB)
docker compose up -d --build origin proxy
curl -si http://localhost:8080/files/obj_00001.bin | head -12   # 1.ª vez: X-Cache: MISS
curl -si http://localhost:8080/files/obj_00001.bin | head -12   # 2.ª vez: X-Cache: HIT
curl -s http://localhost:9090/metrics                           # hits, misses, evicciones, memoria...
```

Política y tamaño por variables de entorno: `CACHE_POLICY=lfu CACHE_SIZE_MB=160 docker compose up -d --force-recreate proxy`.

Seguridad:
```bash
RATE_LIMIT=5 BLOCKED_PATHS=/files/secret docker compose up -d --force-recreate proxy
for i in $(seq 20); do curl -s -o /dev/null -w "%{http_code} " localhost:8080/files/obj_00001.bin; done   # aparecen 429
curl -s -o /dev/null -w "%{http_code}\n" localhost:8080/files/secret/x                                    # 403
curl -s -o /dev/null -w "%{http_code}\n" -X POST localhost:8080/files/obj_00001.bin                       # 405
```

## Experimentos

```bash
python3 scripts/gen_content.py --files 2000
python3 scripts/run_experiments.py --mode docker        # matriz completa: 75 corridas ≈ 1 h 15 min
python3 scripts/availability_test.py                    # origen caído → results/availability.json
python3 scripts/analyze.py                              # results/summary.md + results/figures/*.png
```

- Matriz: {sin caché, LRU, LFU} × tamaños de caché {32 MB, 160 MB} × {10, 100, 1000} clientes × 5 repeticiones.
- Cada escenario arranca un proxy nuevo (caché fría), **calienta 15 s**, reinicia contadores y **mide 30 s**.
- Carga con distribución **Zipf** (α = 0.9) sobre 2000 archivos de 4 KB a 2 MB; el contenido total (~300 MB) supera la caché pequeña (~10 %) y también la grande (~50 %), así que las políticas se distinguen.
- Hit ratio medido en el propio proxy (`/metrics`); CPU y memoria con `docker stats`.
- Mejora propuesta: repetir con caché particionada y comparar contención del mutex:
  `python3 scripts/run_experiments.py --shards 16 --tag sharded --out results/results_sharded.csv`.
- Prueba rápida sin Docker (solo desarrollo): `python3 scripts/run_experiments.py --mode local --quick`.

## Tests
```bash
go test -race ./...
```

## Limitaciones conocidas
Solo GET; sin HTTPS/CONNECT; no implementa `Vary` (se elimina `Accept-Encoding` hacia el origen); no colapsa peticiones concurrentes al mismo recurso (thundering herd); objetos mayores a `MAX_OBJECT_MB` (8) no se cachean; LFU usa heap (O(log n)).

## Licencia
MIT — ver `LICENSE`.
