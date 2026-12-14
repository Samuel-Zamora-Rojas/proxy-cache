#!/usr/bin/env python3
"""Corre la matriz completa de experimentos y guarda results/results.csv.

  Docker (el entorno de la entrega):  python3 scripts/run_experiments.py --mode docker
  Local sin Docker (desarrollo):      python3 scripts/run_experiments.py --mode local --quick

Matriz: política (none/lru/lfu) x tamaño de caché x clientes x repeticiones.
'none' no depende del tamaño de caché, así que se corre una sola vez por (clientes, rep).
Cada escenario arranca un proxy NUEVO (caché fría), calienta, mide y guarda una fila.
"""
import argparse, csv, json, os, subprocess, sys, threading, time

ap = argparse.ArgumentParser()
ap.add_argument("--mode", choices=["docker", "local"], default="docker")
ap.add_argument("--policies", nargs="+", default=["none", "lru", "lfu"])
ap.add_argument("--sizes", nargs="+", type=float, default=[32, 160], help="tamaños de caché en MB")
ap.add_argument("--clients", nargs="+", type=int, default=[10, 100, 1000])
ap.add_argument("--shards", type=int, default=1, help="particiones de la caché (1 = un solo mutex)")
ap.add_argument("--reps", type=int, default=5)
ap.add_argument("--duration", default="30s")
ap.add_argument("--warmup", default="15s")
ap.add_argument("--files", type=int, default=2000)
ap.add_argument("--alpha", type=float, default=0.9)
ap.add_argument("--out", default="results/results.csv")
ap.add_argument("--tag", default="", help="etiqueta para distinguir corridas (p. ej. sharded)")
ap.add_argument("--quick", action="store_true", help="prueba rápida: 1 rep, 5s/3s")
a = ap.parse_args()
if a.quick:
    a.reps, a.duration, a.warmup = 1, "5s", "3s"

os.makedirs(os.path.dirname(a.out), exist_ok=True)
FIELDS = ["tag", "policy", "cache_mb", "shards", "clients", "rep", "requests", "errors", "throughput_rps",
          "mb_per_s", "avg_ms", "p50_ms", "p95_ms", "p99_ms", "max_ms", "hit_ratio", "evictions",
          "heap_alloc_mb", "gc_pause_total_ms", "goroutines", "cpu_avg_pct", "cpu_max_pct", "mem_max_mb"]
LOCAL = dict(origin=18081, proxy=18080, metrics=19090)


def sh(cmd, **kw):
    return subprocess.run(cmd, check=True, text=True, capture_output=True, **kw)


# ---------- muestreo de recursos ----------
class Sampler(threading.Thread):
    """Docker: `docker stats`. Local: /proc/<pid>/stat. Guarda CPU% y memoria del PROXY."""
    def __init__(self, getter):
        super().__init__(daemon=True)
        self.getter, self.cpu, self.mem, self.stop = getter, [], [], threading.Event()

    def run(self):
        while not self.stop.is_set():
            try:
                c, m = self.getter()
                self.cpu.append(c); self.mem.append(m)
            except Exception:
                pass
            self.stop.wait(1.0)


def docker_getter(cid):
    def g():
        out = sh(["docker", "stats", "--no-stream", "--format", "{{.CPUPerc}}|{{.MemUsage}}", cid]).stdout.strip()
        cpu, mem = out.split("|")
        used = mem.split("/")[0].strip()
        num = float("".join(ch for ch in used if ch.isdigit() or ch == "."))
        mb = num * {"GiB": 1024, "MiB": 1, "KiB": 1 / 1024, "B": 1 / 1048576}[used.lstrip("0123456789. ")]
        return float(cpu.strip("%")), mb
    return g


def proc_getter(pid):
    hz, state = os.sysconf("SC_CLK_TCK"), {}
    def g():
        f = open(f"/proc/{pid}/stat").read().rsplit(")", 1)[1].split()
        ticks, now = int(f[11]) + int(f[12]), time.time()
        rss = int(open(f"/proc/{pid}/statm").read().split()[1]) * os.sysconf("SC_PAGE_SIZE") / 1048576
        pct = 0.0
        if state:
            pct = (ticks - state["t"]) / hz / (now - state["n"]) * 100
        state.update(t=ticks, n=now)
        return pct, rss
    return g


# ---------- un escenario ----------
def run_scenario(policy, size, clients, rep, procs):
    env = dict(os.environ, CACHE_POLICY=policy, CACHE_SIZE_MB=str(size), CACHE_SHARDS=str(a.shards))
    lg = ["-clients", str(clients), "-duration", a.duration, "-warmup", a.warmup,
          "-files", str(a.files), "-alpha", str(a.alpha)]
    if a.mode == "docker":
        sh(["docker", "compose", "up", "-d", "--force-recreate", "--no-deps", "proxy"], env=env)
        cid = sh(["docker", "compose", "ps", "-q", "proxy"]).stdout.strip()
        sampler = Sampler(docker_getter(cid))
        cmd = ["docker", "compose", "run", "--rm", "--no-deps", "-T", "loadgen",
               "-target", "http://proxy:8080", "-metrics", "http://proxy:9090"] + lg
    else:
        if procs.get("proxy"): procs["proxy"].terminate(); procs["proxy"].wait()
        penv = dict(env, ORIGIN=f"http://127.0.0.1:{LOCAL['origin']}", LISTEN_ADDR=f":{LOCAL['proxy']}",
                    METRICS_ADDR=f":{LOCAL['metrics']}", DEFAULT_TTL="300s")
        procs["proxy"] = subprocess.Popen(["bin/proxy"], env=penv, stderr=subprocess.DEVNULL)
        sampler = Sampler(proc_getter(procs["proxy"].pid))
        cmd = ["bin/loadgen", "-target", f"http://127.0.0.1:{LOCAL['proxy']}",
               "-metrics", f"http://127.0.0.1:{LOCAL['metrics']}"] + lg
    sampler.start()
    r = subprocess.run(cmd, text=True, capture_output=True)
    sampler.stop.set()
    if r.returncode != 0:
        sys.exit(f"loadgen falló:\n{r.stderr[-800:]}")
    d = json.loads(r.stdout.strip().splitlines()[-1])
    px = d.get("proxy") or {}
    cpu = sampler.cpu[1:] or sampler.cpu or [0]
    row = dict(tag=a.tag, policy=policy, cache_mb=0 if policy == "none" else size, shards=a.shards,
               clients=clients, rep=rep, hit_ratio=d.get("hit_ratio", 0), evictions=px.get("evictions", 0),
               heap_alloc_mb=px.get("heap_alloc_mb", 0), gc_pause_total_ms=px.get("gc_pause_total_ms", 0),
               goroutines=px.get("goroutines", 0), cpu_avg_pct=sum(cpu) / len(cpu), cpu_max_pct=max(cpu),
               mem_max_mb=max(sampler.mem or [0]))
    for k in ["requests", "errors", "throughput_rps", "mb_per_s", "avg_ms", "p50_ms", "p95_ms", "p99_ms", "max_ms"]:
        row[k] = d[k]
    return row


def main():
    procs = {}
    if a.mode == "docker":
        sh(["docker", "compose", "up", "-d", "origin"])
        sh(["docker", "compose", "build", "proxy", "loadgen"])
    else:
        for b in ("proxy", "loadgen", "origin"):
            sh(["go", "build", "-o", f"bin/{b}", f"./cmd/{b}"])
        procs["origin"] = subprocess.Popen(["bin/origin", "-addr", f":{LOCAL['origin']}", "-dir", "origin"],
                                           stderr=subprocess.DEVNULL)
        time.sleep(1)

    scenarios = []
    for rep in range(1, a.reps + 1):
        for clients in a.clients:
            for pol in a.policies:
                for size in ([0] if pol == "none" else a.sizes):
                    scenarios.append((pol, size or a.sizes[0], clients, rep))
    new = not os.path.exists(a.out)
    try:
        with open(a.out, "a", newline="") as f:
            w = csv.DictWriter(f, FIELDS)
            if new: w.writeheader()
            for i, (pol, size, clients, rep) in enumerate(scenarios, 1):
                print(f"[{i}/{len(scenarios)}] {pol} {size}MB clientes={clients} rep={rep}", flush=True)
                row = run_scenario(pol, size, clients, rep, procs)
                w.writerow(row); f.flush()
                print(f"    rps={row['throughput_rps']:.0f} p99={row['p99_ms']:.1f}ms hit={row['hit_ratio']:.2%} "
                      f"err={row['errors']} cpu={row['cpu_avg_pct']:.0f}%", flush=True)
    finally:
        for p in procs.values():
            p.terminate()
        if a.mode == "docker":
            subprocess.run(["docker", "compose", "stop", "proxy"], capture_output=True)


if __name__ == "__main__":
    main()
