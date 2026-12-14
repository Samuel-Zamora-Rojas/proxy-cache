# Bitácora de desarrollo y validación

Registro de qué se construyó, cómo se validó y qué ajustes se hicieron. Los datos de las pruebas de
validación **no son resultados del estudio**: sirven para comprobar que el entorno mide lo que dice medir.
Los resultados oficiales salen de `scripts/run_experiments.py` (matriz completa, 5 repeticiones).

## 1. Qué contiene el código

| Parte | Archivo | Qué hace |
|---|---|---|
| Proxy | `cmd/proxy/main.go` | Escucha en TCP :8080, una goroutine por conexión; flujo: rate limit → filtro → caché → origen. RFC 9111 básico: `max-age`, `s-maxage`, `no-store`/`private`/`no-cache`, validación con ETag/Last-Modified, `stale-if-error`. |
| Caché | `internal/cache/` | Interfaz común; LRU (lista + map, O(1)); LFU (min-heap, O(log n)); límite en bytes; opción de particionar en N shards. |
| Rate limiting | `internal/ratelimit/` | Token bucket por IP. |
| Métricas | `:9090/metrics`, `/reset`, `/debug/pprof/` | Contadores, memoria, GC, goroutines. |
| Carga | `cmd/loadgen/main.go` | Clientes concurrentes con distribución Zipf; calienta, mide y reporta latencia (prom/p95/p99), throughput y hit ratio. |
| Experimentos | `scripts/` | `gen_content.py` (contenido del origen), `run_experiments.py` (matriz), `availability_test.py` (origen caído), `analyze.py` (tablas y gráficos). |
| Despliegue | `Dockerfile`, `docker-compose.yml`, `docker/nginx.conf` | Proxy, origen Nginx y cargador con recursos limitados e iguales en todas las pruebas. |

Cada escenario arranca un proxy nuevo (caché fría), calienta 15 s, reinicia contadores y mide 30 s.

## 2. Validación (7 dic 2026)

### 2.1 Pruebas unitarias
`go test -race ./...`: LRU desaloja el menos reciente, LFU el menos frecuente, la capacidad nunca se excede,
acceso concurrente sin condiciones de carrera, objeto mayor que la caché se ignora, token bucket.

### 2.2 Comportamiento funcional (curl, ejecución local y luego en Docker)
MISS en la primera petición y HIT en la segunda (`X-Cache`); REVALIDATED al vencer el TTL; con el origen
detenido, STALE para recursos cacheados y 502 para los no cacheados; 403 en ruta bloqueada y 405 en métodos distintos de GET.

### 2.3 Prueba rápida de la matriz en Docker (`--quick`: 1 repetición, 3 s de calentamiento, 5 s de medición)

**Primera ejecución: inválida.** Todas las configuraciones dieron ~61 % de hit ratio, incluida "sin caché"
(imposible), y `cpu=0 %`. Causa: `docker compose run loadgen` recreaba el contenedor del proxy con los valores
por defecto (LRU, 64 MB) antes de cada medición, ignorando la política del escenario. Corrección:
`run --no-deps` en `run_experiments.py` y `availability_test.py`.

**Segunda ejecución: válida.** Criterios de aceptación: sin caché = 0 % de hit; mayor caché = mayor hit; CPU medida.

| Política | Caché | Clientes | req/s | p99 (ms) | Hit ratio |
|---|---|---|---|---|---|
| sin caché | – | 10 | 1915 | 67.1 | 0.00 % |
| LRU | 32 MB | 10 | 3599 | 66.2 | 49.15 % |
| LRU | 160 MB | 10 | 5775 | 62.3 | 82.52 % |
| LFU | 32 MB | 10 | 4489 | 65.8 | 60.96 % |
| LFU | 160 MB | 10 | 7245 | 59.2 | 86.32 % |
| sin caché | – | 1000 | 2067 | 1181.4 | 0.00 % |
| LRU | 160 MB | 1000 | 5490 | 1093.9 | 82.04 % |
| LFU | 160 MB | 1000 | 6429 | 1007.7 | 84.27 % |

Cero errores en las 15 corridas. Observación preliminar (una repetición, no concluyente): con la misma
caché, LFU acierta más que LRU bajo carga Zipf, y la caché casi triplica el throughput respecto a no usarla.

## 3. Decisiones de diseño
- Tamaños de caché 32 y 160 MB (en lugar de 50 y 500 MB de la propuesta): el contenido del origen pesa ~325 MB;
  con 500 MB todo cabría y LRU y LFU serían indistinguibles. 32 MB cubre ~10 % y 160 MB ~50 % del contenido.
- Distribución Zipf con α = 0.9 (rango típico del tráfico web según Breslau et al., 1999).
- El hit ratio se mide en el proxy (`/metrics`), no desde el cliente.
- Solo GET, sin HTTPS/CONNECT, sin `Vary` y sin colapsar peticiones concurrentes al mismo recurso: limitaciones asumidas.

## 4. Experimentos completos (14 dic 2026)

### 4.1 Matriz base
75 corridas (3 políticas × 2 tamaños × 3 niveles de concurrencia × 5 repeticiones), 0 errores. Resumen en
`results/summary_base.md`, datos crudos en `results/results.csv`, gráficos en `results/figures_base/`.

### 4.2 Caché particionada (16 shards)
24 corridas (LRU y LFU × 2 tamaños × 100 y 1000 clientes × 3 repeticiones), 0 errores. Datos en
`results/results_sharded.csv`, resumen en `results/summary_sharded.md`, gráficos en `results/figures/`.
El particionado no aumentó el throughput (−4 % a −16 %).

### 4.3 Prueba de disponibilidad (origen caído)
- **Primera versión: inválida.** Dio 0,96 s de "recuperación" porque consideraba recuperado el servicio al recibir
  un 200, pero el contenido vencido servido por `stale-if-error` (`STALE`) también responde 200. Además el
  calentamiento cacheó todo el catálogo, por lo que no se mostraba el caso de un recurso no cacheado.
- **Corrección:** `scripts/availability_test.py` consulta desde el host, agrega recursos nunca vistos (deben dar 502)
  y mide la recuperación como el primer momento en que el proxy vuelve a validar contra el origen (respuesta que ya no es `STALE`).
- **Resultado válido** (`results/availability.json`, una ejecución): con el origen detenido, 200/200 recursos cacheados
  respondieron 200 `STALE`; 20/20 recursos nunca vistos respondieron 502; el proxy volvió a validar contra el origen en 0,11 s.

## 5. Observaciones y limitaciones
- El proxy opera al límite de su cuota de CPU (≈200 % con 2 CPU) en todas las corridas, incluso sin caché:
  el cuello de botella es la CPU del contenedor, no la contención del mutex.
- El p99 con 1000 clientes ronda 1 s en todas las configuraciones y no distingue entre políticas.
- La memoria crece con la concurrencia (hasta ≈840 MB con 1000 clientes) porque cada respuesta se almacena completa antes de enviarse.
- El hit ratio se mide por petición, no por bytes.

## 6. Contenido de `results/`
| Archivo o carpeta | Qué es |
|---|---|
| `results.csv` | 75 corridas de la matriz base |
| `results_sharded.csv` | corridas con 16 particiones |
| `availability.json` | prueba de disponibilidad válida |
| `summary_base.md`, `summary_sharded.md` | tablas resumen (promedio ± desviación estándar) |
| `figures_base/` | gráficos de la matriz base |
| `figures/` | gráficos de la caché particionada (la última ejecución de `analyze.py` sobrescribe esta carpeta) |
| `validacion_rapida.csv` | prueba rápida de validación (1 repetición); no es resultado del estudio |
| `log_experimentos.txt` | salida completa de la corrida |

## 7. Siguiente
Experimento con más CPU para el proxy (opcional), conclusiones, demo y presentación final.
