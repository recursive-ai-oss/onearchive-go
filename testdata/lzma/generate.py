#!/usr/bin/env python3
"""Writes the LZMA test vectors with Python's lzma module (liblzma).

Usage: python3 generate.py, in this directory.
"""
import hashlib
import lzma
import random

rng = random.Random(1)
WORDS = ["archive", "block", "chunk", "dictionary", "entry", "filter", "header", "index"]


def text(n):
    s = ""
    while len(s) < n:
        s += f"{rng.choice(WORDS)} {rng.randrange(1000)}\n"
    return s[:n].encode()


def noise(n):
    return bytes(rng.getrandbits(8) for _ in range(n))


head = text(20000)
mixed = head + noise(3000) + bytes(5000) + head + b"abc" * 2000 + text(10000)
chunks = text(150000) + noise(70000) + text(30000) + bytes(2 << 20)


def alone(data, **options):
    return lzma.compress(data, lzma.FORMAT_ALONE, filters=[{"id": lzma.FILTER_LZMA1, **options}])


def raw2(data, **options):
    return lzma.compress(data, lzma.FORMAT_RAW, filters=[{"id": lzma.FILTER_LZMA2, **options}])


vectors = {
    "mixed.lzma": (alone(mixed, preset=6), mixed),
    "window-4k.lzma": (alone(mixed, preset=1, dict_size=4096), mixed),
    "context.lzma": (alone(mixed, preset=6, lc=2, lp=2, pb=1, dict_size=1 << 16), mixed),
    "empty.lzma": (alone(b"", preset=6), b""),
    "chunks.lzma2": (raw2(chunks, preset=1, dict_size=1 << 16), chunks),
}
with open("manifest.tsv", "w") as manifest:
    for name, (packed, data) in vectors.items():
        with open(name, "wb") as f:
            f.write(packed)
        manifest.write(f"{name}\t{len(data)}\t{hashlib.sha256(data).hexdigest()}\n")
