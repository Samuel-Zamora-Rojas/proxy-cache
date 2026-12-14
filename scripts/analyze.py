#!/usr/bin/env python3
"""Lee results/results.csv y genera tablas (promedio ± desv. estándar) y gráficos en results/figures/."""
import argparse, os
import pandas as pd
import matplotlib
matplotlib.use("Agg")
import matplotlib.pyplot as plt

ap = argparse.ArgumentParser()
ap.add_argument("--csv", default="results/results.csv")
ap.add_argument("--tag", default=None, help="filtrar por etiqueta")
a = ap.parse_args()

df = pd.read_csv(a.csv, keep_default_na=False, na_values=[])
df["tag"] = df["tag"].astype(str)
if a.tag is not None:
    df = df[df["tag"] == a.tag]
os.makedirs("results/figures", exist_ok=True)

keys = ["policy", "cache_mb", "clients"]
metrics = ["throughput_rps", "avg_ms", "p95_ms", "p99_ms", "hit_ratio", "cpu_avg_pct", "mem_max_mb", "errors"]
g = df.groupby(keys)[metrics].agg(["mean", "std"]).round(3)
g.to_csv("results/summary.csv")
with open("results/summary.md", "w") as f:
    f.write("# Resumen (promedio ± desviación estándar entre repeticiones)\n\n")
    f.write("| política | caché MB | clientes | rps | p95 ms | p99 ms | hit ratio | CPU % | mem MB |\n|---|---|---|---|---|---|---|---|---|\n")
    for (pol, mb, cl), r in g.iterrows():
        pm = lambda m, d=1: f"{r[(m,'mean')]:.{d}f} ± {0 if pd.isna(r[(m,'std')]) else r[(m,'std')]:.{d}f}"
        f.write(f"| {pol} | {mb:g} | {cl} | {pm('throughput_rps',0)} | {pm('p95_ms')} | {pm('p99_ms')} | "
                f"{pm('hit_ratio',3)} | {pm('cpu_avg_pct',0)} | {pm('mem_max_mb',0)} |\n")

def curves(metric, ylabel, fname, logy=False):
    sizes = sorted(s for s in df["cache_mb"].unique() if s > 0) or [0]
    fig, axes = plt.subplots(1, len(sizes), figsize=(5.5 * len(sizes), 4), sharey=True, squeeze=False)
    for ax, size in zip(axes[0], sizes):
        for pol, style in [("none", "k--"), ("lru", "o-"), ("lfu", "s-")]:
            d = df[(df.policy == pol) & ((df.cache_mb == size) | (pol == "none"))]
            if d.empty: continue
            s = d.groupby("clients")[metric].agg(["mean", "std"]).fillna(0)
            ax.errorbar(s.index, s["mean"], yerr=s["std"], fmt=style, capsize=3, label=pol.upper() if pol != "none" else "sin caché")
        ax.set_xscale("log"); ax.set_xlabel("clientes concurrentes"); ax.set_title(f"caché {size:g} MB" if size else "")
        if logy: ax.set_yscale("log")
        ax.grid(alpha=.3)
    axes[0][0].set_ylabel(ylabel); axes[0][-1].legend()
    fig.tight_layout(); fig.savefig(f"results/figures/{fname}.png", dpi=150); plt.close(fig)

curves("p99_ms", "latencia p99 (ms)", "latencia_p99", logy=True)
curves("p95_ms", "latencia p95 (ms)", "latencia_p95", logy=True)
curves("throughput_rps", "throughput (peticiones/s)", "throughput")
curves("hit_ratio", "hit ratio", "hit_ratio")
curves("cpu_avg_pct", "CPU promedio del proxy (%)", "cpu")
print(open("results/summary.md").read())
print("Gráficos en results/figures/")
