# Benchmarks

Speed and output size beside other Go libraries, and beside our C# libraries
where no Go library does the same work. Some rows are behind; they are listed
first.

## How this was measured

- AMD Ryzen 9 7950X3D (16 cores, 32 threads), Linux, Go 1.26.8. One processor
  per row, four for the parallel tables.
- **The machine was shared and busy** (one-minute load 14 to 50 during the timed
  runs). Absolute speeds move a lot, so none are given. In each of three rounds,
  ours and theirs ran one after the other, and the ratio is our speed divided by
  theirs in that round. The tables show the median and, in brackets, the range.
  **Above 1, we are faster.** A wide range means a less certain figure.
- Corpus: the Silesia files as one tar (211,948,032 bytes). Rows marked † are
  too slow for that and use a fixed part of it: the first 2 MiB of each file
  (25,180,160 bytes). Sizes are in MB of 10^6 bytes, of the input named.
- **Pure Go** is the other library built with `-tags noasm,purego`, and is the
  comparison we judge ourselves by. **Default build** is the library as it
  comes. "Same build" means the tags change nothing in the code measured.
  Ours has no assembly and no `unsafe` and has one build.
- For compression, our level is the fastest one whose output is at most 1%
  larger than theirs, as picked from a single first pass. Every level of ours
  can be tried with `bench/run.sh`.
- A decompression row gives both libraries the same stream. Every timed output
  was checked.

Versions: klauspost/compress 1.21.0, pierrec/lz4 4.2.0, andybalholm/brotli
1.3.0, go-brrr 1.3.1, ulikunitz/xz 0.5.18, therootcompany/xz 1.0.1, lzip-go
0.3.8, dsnet/compress 0.0.1, bodgit/sevenzip 1.6.5, unxed/sevenzip 0.1.8,
saranrapjs/deflate64 (8 October 2026), stangelandcl/ppmd 0.1.1, go-lzx 1.0.0,
the Go 1.26.8 standard library, and RecursiveAI.OneCompress and
RecursiveAI.OneArchive 1.2.2 on .NET 10.0.14.

`bench/` holds the code; [its README](../bench/README.md) says how to run it.

## Where another library is faster

Against pure Go builds:

- **Deflate, gzip, zlib, zip:** klauspost/compress compresses faster at its
  fastest setting (ours 0.84 to 0.89), and by a few percent in Deflate and gzip
  at its default (0.96, 0.97).
- **Zstandard:** klauspost/compress is slightly faster at compressing at its
  fastest and default settings (0.95 to 0.98), and in streaming at "better"
  (0.87, with a very wide range).
- **LZ4:** pierrec/lz4 decompresses its level 9 streams slightly faster (0.98).
- **Brotli:** go-brrr compresses faster at quality 0 (0.75) and decompresses
  faster (0.71). Its pure Go build still uses `unsafe`.

Default builds are a larger step. klauspost/compress uses assembly by default
for Zstandard and unaligned `unsafe` loads for Deflate; pierrec/lz4 and go-brrr
use assembly.

- **Zstandard, klauspost/compress default build:** streaming decompression is
  close to twice as fast as ours (0.53, 0.55), decompression in one call is
  faster (0.93), and compression is faster at the fastest and default settings
  (ours 0.68 to 0.75) and slightly at the best (0.93, 0.98).
- **LZ4, pierrec/lz4 default build:** faster at fast compression and at
  decompression (ours 0.63 to 0.66).
- **Brotli, go-brrr default build:** faster at qualities 0 and 6 and at
  decompression (ours 0.49 to 0.73).
- **Deflate family, klauspost/compress default build:** faster at its fastest
  and default settings (ours 0.81 to 0.91), and slightly at decompressing
  Deflate and reading zips (0.95, 0.94).

Beside the C# libraries (no Go library does this work, or does it at one
setting only), C# is faster at PPMd (ours 0.51 to 0.74, except at the highest
levels), 7z writing (0.71 to 0.77), Zstandard dictionary training (0.61, 0.71)
and, by a little, Deflate64 level 6 (0.94).

go-lzx has no row: its output differed from the input on the LZX stream made
from this corpus, which ours and the C# library both decode.

## Deflate

Compression:

| Against | Their setting | Our level | Ours, MB | Theirs, MB | vs pure Go | vs default build |
|---|---|---|---|---|---|---|
| klauspost/compress | fastest (1) | 1 | 79.9 | 80.0 | 0.84 (0.83–0.88) | 0.87 (0.83–0.94) |
| klauspost/compress | default (5) | 2 | 72.0 | 71.4 | 0.96 (0.94–1.02) | 0.89 (0.84–0.94) |
| klauspost/compress | best (9) | 5 | 68.4 | 68.2 | 2.62 (2.54–2.67) | 2.66 (2.59–2.73) |
| standard library | fastest (1) | 1 | 79.9 | 80.0 | 1.51 (1.48–1.57) | same build |
| standard library | default (6) | 4 | 69.0 | 68.9 | 1.41 (1.39–1.42) | same build |
| standard library | best (9) | 4 | 69.0 | 68.5 | 3.41 (3.37–3.52) | same build |

Decompression:

| Stream | Against | vs pure Go | vs default build |
|---|---|---|---|
| standard library, level 6 | klauspost/compress | 1.09 (1.03–1.10) | 0.95 (0.95–0.98) |
| standard library, level 6 | standard library | 2.48 (2.38–2.50) | same build |

## gzip

Compression:

| Against | Their setting | Our level | Ours, MB | Theirs, MB | vs pure Go | vs default build |
|---|---|---|---|---|---|---|
| klauspost/compress | fastest (1) | 1 | 79.9 | 80.0 | 0.85 (0.83–0.86) | 0.81 (0.73–0.84) |
| klauspost/compress | default (5) | 2 | 72.0 | 71.4 | 0.97 (0.92–0.98) | 0.88 (0.88–0.92) |
| klauspost/compress | best (9) | 5 | 68.4 | 68.2 | 2.58 (2.55–2.68) | 2.56 (2.48–2.73) |
| standard library | fastest (1) | 1 | 79.9 | 80.0 | 1.58 (1.57–1.61) | same build |
| standard library | default (6) | 4 | 69.0 | 68.9 | 1.36 (1.34–1.56) | same build |
| standard library | best (9) | 4 | 69.0 | 68.5 | 3.31 (3.19–3.76) | same build |

Decompression:

| Stream | Against | vs pure Go | vs default build |
|---|---|---|---|
| standard library, level 6 | klauspost/compress | 1.07 (1.00–1.16) | 1.01 (0.94–1.03) |
| standard library, level 6 | standard library | 2.49 (2.49–2.70) | same build |

## zlib

Compression:

| Against | Their setting | Our level | Ours, MB | Theirs, MB | vs pure Go | vs default build |
|---|---|---|---|---|---|---|
| klauspost/compress | fastest (1) | 1 | 79.9 | 80.0 | 0.89 (0.88–1.04) | 0.90 (0.81–0.91) |
| klauspost/compress | default (5) | 2 | 72.0 | 71.4 | 1.00 (0.99–1.01) | 0.91 (0.90–0.93) |
| klauspost/compress | best (9) | 5 | 68.4 | 68.2 | 2.79 (2.69–2.82) | 2.72 (2.57–3.03) |
| standard library | fastest (1) | 1 | 79.9 | 80.0 | 1.48 (1.47–1.84) | same build |
| standard library | default (6) | 4 | 69.0 | 68.9 | 1.37 (1.35–1.42) | same build |
| standard library | best (9) | 4 | 69.0 | 68.5 | 3.24 (3.06–3.34) | same build |

Decompression:

| Stream | Against | vs pure Go | vs default build |
|---|---|---|---|
| standard library, level 6 | klauspost/compress | 1.15 (1.13–1.21) | 1.06 (0.99–1.09) |
| standard library, level 6 | standard library | 2.53 (2.40–2.66) | same build |

## Zip

Writing:

| Against | Their setting | Our level | Ours, MB | Theirs, MB | vs pure Go | vs default build |
|---|---|---|---|---|---|---|
| klauspost/compress | fastest (1) | 1 | 79.9 | 80.1 | 0.89 (0.85–0.90) | 0.86 (0.83–0.89) |
| klauspost/compress | default | 2 | 72.0 | 71.4 | 1.02 (0.92–1.04) | 0.91 (0.83–0.91) |
| klauspost/compress | best (9) | 5 | 68.4 | 68.1 | 2.68 (2.47–2.79) | 2.54 (2.44–3.27) |
| standard library | fastest (1) | 1 | 79.9 | 80.0 | 1.56 (1.56–1.57) | same build |
| standard library | default | 4 | 69.0 | 69.4 | 1.04 (1.02–1.09) | same build |
| standard library | best (9) | 4 | 69.0 | 68.5 | 3.57 (3.53–3.63) | same build |

Reading:

| Archive | Against | vs pure Go | vs default build |
|---|---|---|---|
| standard library, default | klauspost/compress | 1.02 (0.94–1.03) | 0.94 (0.89–0.95) |
| standard library, default | standard library | 2.79 (2.75–2.90) | same build |

## Zstandard, streaming

Compression:

| Against | Their setting | Our level | Ours, MB | Theirs, MB | vs pure Go | vs default build |
|---|---|---|---|---|---|---|
| klauspost/compress | fastest | 1 | 73.0 | 73.7 | 0.98 (0.97–1.02) | 0.75 (0.72–0.77) |
| klauspost/compress | default | 3 | 66.7 | 67.5 | 0.95 (0.89–0.99) | 0.70 (0.69–0.80) |
| klauspost/compress | better | 5 | 63.2 | 64.4 | 0.87 (0.79–2.37) | 1.01 (0.95–1.49) |
| klauspost/compress | best | 9 | 59.5 | 59.1 | 1.20 (0.95–1.24) | 0.98 (0.93–1.01) |

Decompression:

| Stream | Against | vs pure Go | vs default build |
|---|---|---|---|
| klauspost/compress, default | klauspost/compress | 1.14 (1.02–1.20) | 0.53 (0.50–0.56) |
| ours, level 3 | klauspost/compress | 1.23 (1.03–1.29) | 0.55 (0.54–0.62) |

## Zstandard, one call on a whole buffer

Compression:

| Against | Their setting | Our level | Ours, MB | Theirs, MB | vs pure Go | vs default build |
|---|---|---|---|---|---|---|
| klauspost/compress | fastest | 1 | 73.0 | 73.7 | 0.98 (0.95–1.08) | 0.72 (0.69–0.80) |
| klauspost/compress | default | 3 | 66.7 | 67.5 | 0.98 (0.88–1.01) | 0.68 (0.68–0.80) |
| klauspost/compress | better | 5 | 63.2 | 64.4 | 1.00 (0.80–1.13) | 1.00 (0.73–1.17) |
| klauspost/compress | best | 9 | 59.5 | 59.1 | 1.38 (0.92–1.40) | 0.93 (0.74–1.11) |

Decompression:

| Stream | Against | vs pure Go | vs default build |
|---|---|---|---|
| klauspost/compress, default | klauspost/compress | 1.61 (1.43–1.68) | 0.93 (0.91–0.98) |

## Zstandard dictionary training

The size columns are the total of records the trainer did not see, each compressed alone with the trained dictionary.

| Against | Their setting | Our level | Ours, MB | Theirs, MB | vs pure Go | vs default build |
|---|---|---|---|---|---|---|
| klauspost/compress | fastest | fixed † | 4.03 | 4.10 | 4.43 (4.37–6.23) | 4.90 (4.31–4.91) |
| klauspost/compress | default | search † | 4.05 | 4.10 | 2.93 (2.76–4.42) | 2.98 (2.65–3.67) |
| onearchive for C# 1.2.2 | parameter search | search † | 4.05 | 4.05 | 0.61 (0.56–0.64) | one build |
| onearchive for C# 1.2.2 | fixed parameters | fixed † | 4.03 | 4.04 | 0.71 (0.71–1.82) | one build |

## LZ4

Compression:

| Against | Their setting | Our level | Ours, MB | Theirs, MB | vs pure Go | vs default build |
|---|---|---|---|---|---|---|
| pierrec/lz4 | fastest, default | 1 | 95.5 | 95.1 | 1.02 (0.99–1.04) | 0.63 (0.63–0.65) |
| pierrec/lz4 | best (9) | 3 | 82.1 | 81.8 | 2.52 (2.45–2.59) | 1.99 (1.79–2.01) |

Decompression:

| Stream | Against | vs pure Go | vs default build |
|---|---|---|---|
| pierrec/lz4, level 9 | pierrec/lz4 | 0.98 (0.93–0.98) | 0.66 (0.59–0.68) |
| pierrec/lz4, fast | pierrec/lz4 | 1.01 (1.00–1.15) | 0.64 (0.63–0.67) |

## Brotli

andybalholm/brotli is the comparison we judge ourselves by.

Compression:

| Against | Their setting | Our level | Ours, MB | Theirs, MB | vs pure Go | vs default build |
|---|---|---|---|---|---|---|
| andybalholm/brotli | fastest (0) | 0 | 72.0 | 78.4 | 1.14 (0.91–1.14) | same build |
| andybalholm/brotli | default (6) | 4 | 59.9 | 59.4 | 1.34 (1.23–1.41) | same build |
| andybalholm/brotli | best (11) | 11 † | 8.53 | 8.49 | 2.14 (2.07–2.62) | same build |
| go-brrr | fastest (0) | 0 | 72.0 | 78.4 | 0.75 (0.70–0.77) | 0.49 (0.40–0.52) |
| go-brrr | default (6) | 4 † | 9.47 | 9.47 | 1.04 (0.85–1.22) | 0.56 (0.52–0.58) |
| go-brrr | best (11) | 11 † | 8.53 | 8.49 | 1.46 (1.39–1.49) | 1.07 (1.05–1.29) |

Decompression:

| Stream | Against | vs pure Go | vs default build |
|---|---|---|---|
| andybalholm, level 6 | andybalholm/brotli | 1.31 (1.15–1.54) | same build |
| andybalholm, level 6 | go-brrr | 0.71 (0.61–0.75) | 0.73 (0.70–0.80) |

## LZMA

Compression:

| Against | Their setting | Our level | Ours, MB | Theirs, MB | vs pure Go | vs default build |
|---|---|---|---|---|---|---|
| ulikunitz/xz | fastest (dictionary 64 KiB) | 0 | 61.4 | 63.0 | 1.50 (1.47–1.60) | same build |
| ulikunitz/xz | default | 1 † | 9.47 | 9.55 | 3.22 (2.92–3.92) | same build |
| ulikunitz/xz | best (dictionary 64 MiB) | 1 † | 9.47 | 9.56 | 3.76 (2.99–5.03) | same build |

Decompression:

| Stream | Against | vs pure Go | vs default build |
|---|---|---|---|
| ours, level 6 | ulikunitz/xz | 1.76 (1.76–2.13) | same build |
| ulikunitz, default | ulikunitz/xz | 1.90 (1.80–1.91) | same build |

## xz

Compression:

| Against | Their setting | Our level | Ours, MB | Theirs, MB | vs pure Go | vs default build |
|---|---|---|---|---|---|---|
| ulikunitz/xz | fastest (dictionary 64 KiB) | 0 | 61.4 | 63.0 | 1.28 (1.05–1.73) | same build |
| ulikunitz/xz | default | 1 † | 9.47 | 9.55 | 2.42 (2.37–2.48) | same build |
| ulikunitz/xz | best (dictionary 64 MiB) | 1 † | 9.47 | 9.56 | 3.18 (2.43–3.59) | same build |

Decompression:

| Stream | Against | vs pure Go | vs default build |
|---|---|---|---|
| ours, level 6 | ulikunitz/xz | 2.14 (2.00–2.15) | same build |
| ulikunitz, default | ulikunitz/xz | 1.95 (1.72–2.13) | same build |
| ours, level 6 | therootcompany/xz | 1.31 (1.23–1.43) | same build |
| ulikunitz, default | therootcompany/xz | 1.34 (1.16–1.49) | same build |

## lzip

Compression:

| Against | Their setting | Our level | Ours, MB | Theirs, MB | vs pure Go | vs default build |
|---|---|---|---|---|---|---|
| lzip-go | fastest (dictionary 64 KiB) | 0 | 62.8 | 63.0 | 1.44 (1.41–1.52) | same build |
| lzip-go | default | 1 † | 9.59 | 9.55 | 1.22 (1.19–1.30) | same build |
| lzip-go | best (dictionary 64 MiB) | 1 † | 9.59 | 9.56 | 1.68 (1.64–2.08) | same build |

Decompression:

| Stream | Against | vs pure Go | vs default build |
|---|---|---|---|
| ours, level 6 | lzip-go | 1.79 (1.73–1.80) | same build |
| lzip-go, default | lzip-go | 1.84 (1.72–1.99) | same build |

## bzip2

Compression:

| Against | Their setting | Our level | Ours, MB | Theirs, MB | vs pure Go | vs default build |
|---|---|---|---|---|---|---|
| dsnet/compress | fastest (1) | 2 | 58.1 | 65.3 | 1.34 (1.34–1.42) | same build |
| dsnet/compress | default (6) | 4 † | 8.55 | 9.29 | 1.50 (1.43–1.59) | same build |
| dsnet/compress | best (9) | 4 † | 8.55 | 9.30 | 1.58 (1.50–1.59) | same build |

Decompression:

| Stream | Against | vs pure Go | vs default build |
|---|---|---|---|
| dsnet, level 9 | standard library | 1.37 (1.29–1.40) | same build |
| dsnet, level 9 | dsnet/compress | 1.06 (1.05–1.12) | same build |

## Tar

Writing:

| Against | Their setting | Our level | Ours, MB | Theirs, MB | vs pure Go | vs default build |
|---|---|---|---|---|---|---|
| standard library | default | 1 | 212.0 | 211.9 | 1.03 (1.02–1.04) | same build |

Reading:

| Archive | Against | vs pure Go | vs default build |
|---|---|---|---|
| standard library, default | standard library | 1.05 (0.97–1.13) | same build |

## 7z

Reading:

| Archive | Against | vs pure Go | vs default build |
|---|---|---|---|
| ours, level 5 | bodgit/sevenzip | 1.81 (1.81–2.05) | same build |
| unxed, default | bodgit/sevenzip | 2.02 (1.91–2.10) | same build |
| ours, level 5 | unxed/sevenzip | 1.10 (1.06–1.13) | 1.11 (1.02–1.17) |
| unxed, default | unxed/sevenzip | 1.13 (1.10–1.13) | 1.05 (1.04–1.08) |

Writing:

| Against | Their setting | Our level | Ours, MB | Theirs, MB | vs pure Go | vs default build |
|---|---|---|---|---|---|---|
| unxed/sevenzip | default | 1 † | 9.13 | 11.4 | 1.19 (1.11–1.71) | 1.07 (0.95–1.12) |
| onearchive for C# 1.2.2 | level 1 | 1 † | 9.13 | 9.13 | 0.71 (0.71–0.78) | one build |
| onearchive for C# 1.2.2 | level 5 | 5 † | 8.33 | 8.34 | 0.75 (0.69–0.84) | one build |
| onearchive for C# 1.2.2 | level 9 | 5 † | 8.33 | 8.28 | 0.77 (0.71–1.15) | one build |

## Deflate64

Compression:

| Against | Their setting | Our level | Ours, MB | Theirs, MB | vs pure Go | vs default build |
|---|---|---|---|---|---|---|
| onearchive for C# 1.2.2 | level 1 | 2 † | 10.4 | 10.4 | 1.40 (1.38–1.53) | one build |
| onearchive for C# 1.2.2 | level 6 | 7 † | 9.78 | 9.72 | 0.94 (0.91–0.96) | one build |
| onearchive for C# 1.2.2 | level 9 | 7 † | 9.78 | 9.70 | 1.34 (1.31–1.40) | one build |

Decompression:

| Stream | Against | vs pure Go | vs default build |
|---|---|---|---|
| ours, level 6 | saranrapjs/deflate64 | 3.16 (3.14–3.25) | same build |

## PPMd variant H (7z)

Compression:

| Against | Their setting | Our level | Ours, MB | Theirs, MB | vs pure Go | vs default build |
|---|---|---|---|---|---|---|
| onearchive for C# 1.2.2 | level 1 | 1 † | 8.55 | 8.55 | 0.55 (0.54–0.56) | one build |
| onearchive for C# 1.2.2 | level 5 | 4 † | 8.10 | 8.03 | 0.59 (0.54–0.75) | one build |
| onearchive for C# 1.2.2 | level 9 | 6 † | 7.97 | 7.94 | 1.06 (0.86–1.11) | one build |

Decompression:

| Stream | Against | vs pure Go | vs default build |
|---|---|---|---|
| ours, level 5 † | stangelandcl/ppmd | 1.94 (1.33–2.08) | same build |
| ours, level 5 † | onearchive for C# 1.2.2 | 0.74 (0.72–0.79) | one build |

## PPMd variant I (zip)

Compression:

| Against | Their setting | Our level | Ours, MB | Theirs, MB | vs pure Go | vs default build |
|---|---|---|---|---|---|---|
| onearchive for C# 1.2.2 | level 1 | 1 † | 8.55 | 8.55 | 0.51 (0.43–0.58) | one build |
| onearchive for C# 1.2.2 | level 5 | 4 † | 8.04 | 7.97 | 0.67 (0.62–0.79) | one build |
| onearchive for C# 1.2.2 | level 9 | 4 † | 8.04 | 8.05 | 2.33 (2.03–2.34) | one build |

Decompression:

| Stream | Against | vs pure Go | vs default build |
|---|---|---|---|
| ours, level 5 † | onearchive for C# 1.2.2 | 0.69 (0.50–0.92) | one build |

## LZX

| Stream | Against | vs pure Go | vs default build |
|---|---|---|---|
| window 2 MiB | onearchive for C# 1.2.2 | 1.72 (1.61–2.20) | one build |

## Zstandard on four processors

| Against | Their setting | Our level | Ours, MB | Theirs, MB | vs pure Go | vs default build |
|---|---|---|---|---|---|---|
| klauspost/compress | fastest | 1 † | 11.2 | 11.6 | 1.65 (1.65–1.78) | 1.32 (1.11–1.32) |
| klauspost/compress | default | 3 † | 10.3 | 10.4 | 1.68 (1.44–1.87) | 1.47 (1.31–1.64) |
| klauspost/compress | better | 3 † | 10.3 | 10.3 | 3.54 (2.84–3.93) | 2.73 (2.35–3.10) |
| klauspost/compress | best | 7 † | 9.64 | 9.57 | 4.99 (4.57–5.62) | 4.21 (3.69–5.64) |

## xz on four processors

No other Go library compresses xz in parallel. These rows set our parallel encoder (8 MiB jobs) beside our own one-threaded one.

| Against | Their setting | Our level | Ours, MB | Theirs, MB | vs pure Go | vs default build |
|---|---|---|---|---|---|---|
| our one-threaded encoder | - | 1 † | 9.47 | 9.47 | 2.73 (2.25–2.83) | one build |
| our one-threaded encoder | - | 6 † | 8.40 | 8.39 | 2.68 (2.56–2.94) | one build |
| our one-threaded encoder | - | 9 † | 8.40 | 8.38 | 3.21 (3.10–3.46) | one build |
