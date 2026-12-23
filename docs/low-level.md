# The low-level packages

The codec packages are built on parts you can use yourself, to write your own
match finder, block layout or container, or to look inside a stream.

| Package | Parts |
|---|---|
| [`flate/flatecore`](https://pkg.go.dev/recursiveai.org/go/onearchive/flate/flatecore) | match finders, block splitter and writer, bit reader, Huffman tables |
| [`zstd/zstdcore`](https://pkg.go.dev/recursiveai.org/go/onearchive/zstd/zstdcore) | match finders, block writer and decoder, FSE and Huffman tables, seek tables |
| [`lzma/lzmacore`](https://pkg.go.dev/recursiveai.org/go/onearchive/lzma/lzmacore) | match finders, probability models, range coder, encoder and decoder |
| [`brotli/brotlicore`](https://pkg.go.dev/recursiveai.org/go/onearchive/brotli/brotlicore) | Huffman codes, bit reader and writer, static dictionary and transforms |
| [`bzip2/bzip2core`](https://pkg.go.dev/recursiveai.org/go/onearchive/bzip2/bzip2core) | run-length stages, block sort, move-to-front, code tables |

To just compress or decompress, use the codec package. The parts of LZ4,
Deflate64, LZX and PPMd are in their own packages.

No type in the `core` packages is safe for concurrent use, except `zstdcore`'s
`Entropy` and `SeekTable`. None panics on bad data.

This writes a Deflate stream from matches chosen by the caller, which any
Deflate decoder reads:

```go
data := []byte("abcabcabcabc")

var block flatecore.Block
block.AddLiteral('a')
block.AddLiteral('b')
block.AddLiteral('c')
if err := block.AddMatch(9, 3); err != nil { // 9 bytes from 3 back
	log.Fatal(err)
}
var out flatecore.BlockWriter
if err := out.WriteBlock(flatecore.Auto, &block, data, true); err != nil {
	log.Fatal(err)
}
out.Align()

back, err := flate.Decompress(nil, out.Bytes())
if err != nil {
	log.Fatal(err)
}
fmt.Printf("%s\n", back)
```
