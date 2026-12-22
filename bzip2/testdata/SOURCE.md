# Test streams

Our own test data (MIT OR Apache-2.0): pseudo-random and generated text, compressed by bzip2 1.0.8. `randomized20k`
is a stream in the old randomised form, built by hand and accepted by that tool.

`derive_randomization.py` measures the randomisation schedule from the tool and writes `../bzip2core/random_table.go`.

| File | SHA-256 of the file | SHA-256 of the content | Size of the content |
|---|---|---|---:|
| `randomized20k.bz2` | `347bb2ff08273bb2845eb8ff9f13b31e5d48dda96ab36accfbfdc03adfbe40a2` | `e5ad9b4af78ffba3982284eda49fef048de57e00783dcd9210799a91aa18eeba` | 20000 |
| `text20k-l1.bz2` | `002c5ab31a5a6175219ac6eb1b6f81a9d1e478b7efa727b7a6972fcc16acbe31` | `a926a65cd944151703f7f2fd117f63251bcf2a3b09a7b9a13e57a513135c4882` | 20000 |
| `concat3-empty-middle.bz2` | `1af4e490b95de4785127e6bbca457464d7a4e6e1e141050648cd749d8f95c319` | `3de01cd322545ba62ba767bac2d6371d1390de6657232383725e7e3c96b8beaa` | 3001 |
| `text300k-l1.bz2` | `8c3b8e7e114ab811c081483e8c5bfc9e5df3ab6ca0b0f8f1fdcfaff6a99d5918` | `f00ddcb94e0a0b22e4098b7f5d41f9459b502f00a4a177c468b821bba9c52567` | 300000 |
