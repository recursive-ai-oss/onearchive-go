# Test data

`words.txt` and `random.bin` were generated for these tests (pseudo-random words
and bytes). The `.br` files were written from them by the `brotli` command line
tool 1.2.1, run as a black box:

| File | Command |
|---|---|
| `words-q1.br`, `words-q5.br`, `words-q11.br` | `brotli -q N -c words.txt` |
| `words-w10.br` | `brotli -q 11 -w 10 -c words.txt` |
| `random.br` | `brotli -q 11 -c random.bin` |
| `zeros-40m.br` | 40 MiB of zero bytes, `brotli -q 9 -c` |
| `empty.br`, `a.br` | no input and the byte `a`, `brotli -c` |

They carry the licence of this repository.
