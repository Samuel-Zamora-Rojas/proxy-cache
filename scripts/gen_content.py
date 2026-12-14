#!/usr/bin/env python3
"""Genera los archivos que servirá el origen (obj_00000.bin ...), con tamaños variados.
Mezcla: 70% pequeños (4-64 KB), 25% medianos (64-512 KB), 5% grandes (0.5-2 MB).
El rango 0 es el más popular en la carga Zipf; los tamaños son independientes de la popularidad."""
import argparse, os, random

ap = argparse.ArgumentParser()
ap.add_argument("--out", default="origin/files")
ap.add_argument("--files", type=int, default=2000)
ap.add_argument("--seed", type=int, default=42)
ap.add_argument("--size-scale", type=float, default=1.0, help="multiplica los tamaños (0.1 para pruebas rápidas)")
a = ap.parse_args()

rng = random.Random(a.seed)
os.makedirs(a.out, exist_ok=True)
total = 0
for i in range(a.files):
    u = rng.random()
    if u < 0.70:   size = rng.randint(4, 64) * 1024
    elif u < 0.95: size = rng.randint(64, 512) * 1024
    else:          size = rng.randint(512, 2048) * 1024
    size = max(1024, int(size * a.size_scale))
    with open(os.path.join(a.out, f"obj_{i:05d}.bin"), "wb") as f:
        f.write(rng.randbytes(size))
    total += size
print(f"{a.files} archivos, {total/1048576:.0f} MB en {a.out}")
