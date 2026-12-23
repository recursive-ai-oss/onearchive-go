# Single codecs

Each codec is a package of its own, in the shape of the standard library.

| Package | Levels (default) |
|---|---|
| `flate`, `zlib`, `gzip` | 0 to 12 (`DefaultLevel`) |
| `deflate64` | 0 to 9 |
| `zstd` | 1 to 22 and negative fast levels (3) |
| `lz4` | 1 to 12 and negative fast levels (1) |
| `brotli` | quality 0 to 11 (11) |
| `bzip2` | 1 to 9 (9) |
| `lzma`, `xz` | presets 0 to 9 |
| `lzip` | 0 to 9 |

## Whole buffers

`Compress` and `Decompress` append to the slice you pass, which may be nil.

```go
data := bytes.Repeat([]byte("compress me. "), 1000)

packed, err := zstd.Compress(nil, data, zstd.DefaultLevel)
if err != nil {
	log.Fatal(err)
}
unpacked, err := zstd.Decompress(nil, packed)
if err != nil {
	log.Fatal(err)
}
fmt.Println(len(data), len(packed) < 100, bytes.Equal(data, unpacked))
```

## Streams

Close a writer to finish its data. The `NewReader` of the formats below returns
no error: a bad header shows at the first `Read`. `Close` on a reader or writer
never closes the one you gave it, and `Reset` reuses it for the next stream.

```go
var packed bytes.Buffer
w, err := gzip.NewWriter(&packed, gzip.DefaultLevel)
if err != nil {
	log.Fatal(err)
}
if _, err := io.WriteString(w, "hello, stream\n"); err != nil {
	log.Fatal(err)
}
if err := w.Close(); err != nil {
	log.Fatal(err)
}

r := gzip.NewReader(&packed)
if _, err := io.Copy(os.Stdout, r); err != nil {
	log.Fatal(err)
}
if err := r.Close(); err != nil {
	log.Fatal(err)
}
```

## Output is limited to 1 GiB

The decompressors stop at 1 GiB of output (64 MiB for a single LZ4 block) with a
`LimitError`, in one call or across a whole stream. Raise the limit for large data, or remove it for data you
trust, such as a long-lived compressed connection:

```go
r := flate.NewReader(conn,
	flate.WithLimits(flate.Limits{MaxTotalSize: flate.Unlimited}))
```

## Packages with something extra

- `lz4` also has the block format: `CompressBlock` and `DecompressBlock`, whose
  sizes you keep.
- `lzma` handles `.lzma` files, raw streams and LZMA2.
- `ppmd` data has no header: the decoder needs the `Params` the encoder used.
- `lzx` only decompresses; it is what cabinet files use.
- `zstd` has [dictionaries and seekable files](zstandard.md), and `zstd` and
  `lzma` can compress on several processors.
