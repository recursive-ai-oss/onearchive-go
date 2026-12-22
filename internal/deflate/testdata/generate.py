#!/usr/bin/env python3
"""Writes the vectors with Python's zlib. plain.bin is made here, by construction."""
import gzip, random, zlib

r = random.Random(1)
words = [bytes(r.choice(b"abcdefghij") for _ in range(r.randint(2, 9))) for _ in range(300)]
plain = bytearray()
while len(plain) < 150_000:
    k = r.random()
    if k < 0.90:
        plain += r.choice(words) + b" "
    elif k < 0.95:
        plain += r.randbytes(r.randint(1, 60))
    elif k < 0.975:
        plain += bytes([r.randrange(256)]) * r.randint(1, 700)  # distance 1
    else:
        d = r.randint(1, 7)  # short distances
        plain += (r.randbytes(d) * 400)[: r.randint(3, 400)]
    if len(plain) > 40_000 and r.random() < 0.002:
        plain += plain[-32768:-32768 + 600]  # the far end of the window
plain = bytes(plain)


def raw(data, level, strategy=zlib.Z_DEFAULT_STRATEGY):
    c = zlib.compressobj(level, zlib.DEFLATED, -15, 8, strategy)
    return c.compress(data) + c.flush()


vectors = {
    "stored.deflate": raw(plain[:70_000], 0),
    "fixed.deflate": raw(plain, 6, zlib.Z_FIXED),
    "level1.deflate": raw(plain, 1),
    "level9.deflate": raw(plain, 9),
    "huffman.deflate": raw(plain[:20_000], 6, zlib.Z_HUFFMAN_ONLY),
}
open("plain.bin", "wb").write(plain)
for name, data in vectors.items():
    open(name, "wb").write(data)
print("zlib", zlib.ZLIB_RUNTIME_VERSION)
