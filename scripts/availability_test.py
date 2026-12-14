#!/usr/bin/env python3
"""Prueba de disponibilidad (solo Docker): ¿el proxy sirve contenido cacheado si el origen cae?

1) proxy con TTL corto (5 s) y stale-if-error largo   2) calentar la caché con tráfico Zipf
3) esperar a que venza el TTL   4) detener el origen
5) con el origen caído consultar: recursos populares, recursos poco populares (ambos ya cacheados)
   y recursos NUNCA vistos (no pueden estar en caché: deben dar 502)
6) levantar el origen y medir cuánto tarda el proxy en volver a validar contra él (respuesta que ya no es STALE).
Las consultas se hacen desde el host contra http://localhost:8080 (puerto publicado por compose).
"""
import json, os, subprocess, time, urllib.error, urllib.request

BASE = os.environ.get("PROXY_URL", "http://localhost:8080")


def sh(cmd, env=None):
    return subprocess.run(cmd, check=True, text=True, capture_output=True, env=env)


def get(path, timeout=10):
    """Devuelve (código HTTP, valor de X-Cache). Código 0 si no hubo respuesta."""
    try:
        with urllib.request.urlopen(BASE + path, timeout=timeout) as r:
            r.read()
            return r.status, r.headers.get("X-Cache", "").upper()
    except urllib.error.HTTPError as e:
        e.read()
        return e.code, e.headers.get("X-Cache", "").upper()
    except Exception:
        return 0, "ERROR"


def probe(paths):
    status, xcache = {}, {}
    for p in paths:
        s, x = get(p)
        status[str(s)] = status.get(str(s), 0) + 1
        xcache[x] = xcache.get(x, 0) + 1
    return {"requests": len(paths), "status": status, "x_cache": xcache}


def wait_recovery(path, limit=60):
    """Segundos hasta que el proxy responde 200 validando contra el origen (REVALIDATED/MISS/HIT), no STALE."""
    t0 = time.time()
    while time.time() - t0 < limit:
        s, x = get(path, timeout=5)
        if s == 200 and x in ("REVALIDATED", "MISS", "HIT"):
            return round(time.time() - t0, 2)
        time.sleep(0.1)
    return None


def wait_ready(path, limit=40):
    t0 = time.time()
    while time.time() - t0 < limit:
        if get(path, timeout=5)[0] == 200:
            return
        time.sleep(0.5)
    raise SystemExit("el proxy no respondió a tiempo")


def main():
    top = [f"/files/obj_{i:05d}.bin" for i in range(100)]
    tail = [f"/files/obj_{i:05d}.bin" for i in range(1900, 2000)]
    unseen = [f"/files/nunca_visto_{i}.bin" for i in range(20)]

    env = dict(os.environ, CACHE_POLICY="lru", CACHE_SIZE_MB="400", DEFAULT_TTL="5s", STALE_IF_ERROR="600s")
    sh(["docker", "compose", "up", "-d", "origin"])
    sh(["docker", "compose", "up", "-d", "--force-recreate", "--no-deps", "proxy"], env=env)
    wait_ready(top[0])
    print("calentando caché (15 s)...", flush=True)
    sh(["docker", "compose", "run", "--rm", "--no-deps", "-T", "loadgen", "-target", "http://proxy:8080",
        "-metrics", "http://proxy:9090", "-clients", "20", "-duration", "15s", "-warmup", "0s"])
    time.sleep(7)  # TTL = 5 s: todas las entradas quedan vencidas

    print("deteniendo origen y consultando...", flush=True)
    sh(["docker", "compose", "stop", "origin"])
    t_down = time.time()
    during = {"populares": probe(top), "poco_populares": probe(tail), "nunca_vistos": probe(unseen)}
    outage_s = round(time.time() - t_down, 1)

    print("levantando origen...", flush=True)
    sh(["docker", "compose", "start", "origin"])
    recovery = wait_recovery(top[0])
    after = probe(unseen[:5])

    res = {
        "duracion_consultas_con_origen_caido_s": outage_s,
        "durante_la_caida": during,
        "segundos_hasta_validar_de_nuevo_contra_origen": recovery,
        "nunca_vistos_tras_recuperar": after,
    }
    os.makedirs("results", exist_ok=True)
    json.dump(res, open("results/availability.json", "w"), indent=2, ensure_ascii=False)
    print(json.dumps(res, indent=2, ensure_ascii=False))


if __name__ == "__main__":
    main()
