# onearchive

Under development. Nothing is published yet, and the API can still change.

Archives and compression in pure Go: read, write and safely extract zip, tar, 7z
and the other common formats, with every codec in one module.

- **One module, the whole job.** Go's standard library stops at tar, zip, gzip,
  zlib, Deflate, LZW and bzip2 decompression. This module adds 7z, cpio, ar,
  ISO 9660 and compound files (the format of .doc, .xls and .msg), cabinet and
  RAR listing, and Zstandard, LZ4, Brotli, LZMA, xz, lzip, bzip2 compression,
  PPMd and more, behind one `Open`.
- **Pure Go.** No cgo, no `unsafe`, no assembly of its own, no dependencies.
- **Safe to extract.** By default nothing is written outside the target
  directory, through a link or over an existing file, and sizes are limited, so
  a decompression bomb ends in an error.
- **Damaged archives.** Damaged zips and compound files can be recovered, with a
  list of what was found wrong.
- **Reproducible.** The same input and options give the same bytes on every
  platform. [Encryption and files read from disk](docs/reproducible.md) need a
  setting.

## Install

```sh
go get recursiveai.org/go/onearchive
```

Go 1.24 or later.

## Extract an archive

The format is recognised from the content, so this works for a `.zip`, a
`.tar.gz`, a `.7z` and the rest:

```go
res, err := onearchive.Extract("backup.tar.gz", "out")
if err != nil {
	log.Fatal(err)
}
fmt.Println(res.Extracted, "entries extracted")
```

## Create one

The name chooses the format and the compression:

```go
w, err := onearchive.Create("photos.tar.zst")
if err != nil {
	log.Fatal(err)
}
defer w.Discard() // removes the unfinished file; does nothing after Close
if err := w.AddPath("photos", ""); err != nil {
	log.Fatal(err)
}
if err := w.Close(); err != nil {
	log.Fatal(err)
}
```

## Formats

| Archive | Read | Write | Read from a stream¹ | Recover | Encryption |
|---|:-:|:-:|:-:|:-:|---|
| zip, ZIP64 | yes | yes | yes | yes | AES read and write; ZipCrypto read only |
| tar (ustar, pax, GNU) | yes | pax, ustar | yes | | |
| 7z | yes² | yes | | | AES-256 read and write |
| cpio (newc, crc, odc) | yes | yes | yes | | |
| ar (common, GNU, BSD) | yes | yes | yes | | |
| ISO 9660 (Joliet, Rock Ridge) | yes | yes | | | |
| Compound file (MS-CFB) | yes | yes | | yes | |
| Cabinet | yes³ | no | | | |
| RAR 5 | **listing and stored entries only** | no | yes | | **not supported** |

¹ From an `io.Reader` that cannot seek. `onearchive.NewStreamReader` also takes
the other archive formats, holding them in memory.
² BCJ2 and other methods outside the list in
[`sevenzip`](https://pkg.go.dev/recursiveai.org/go/onearchive/sevenzip) are
listed but cannot be decoded.
³ Stored, MSZIP and LZX folders. Not Quantum, nor files that continue into
another cabinet.

**Compressed RAR entries are not supported**: they are listed, and reading one
is an error. So are encrypted RAR entries, and RAR 4 archives cannot be read.
Zips split over several files are not supported either.

| Compression | Package | Compress | Decompress |
|---|---|:-:|:-:|
| Deflate, zlib, gzip | `flate`, `zlib`, `gzip` | yes | yes |
| Deflate64 | `deflate64` | yes | yes |
| Zstandard, with dictionaries and seekable files | `zstd` | yes | yes |
| LZ4 frames and blocks | `lz4` | yes | yes |
| Brotli | `brotli` | yes | yes |
| bzip2 | `bzip2` | yes | yes |
| LZMA and LZMA2, xz, lzip | `lzma`, `xz`, `lzip` | yes | yes |
| PPMd (variants H and I) | `ppmd` | yes | yes |
| LZX | `lzx` | no | yes |

Branch (BCJ) and Delta filters are in `filter`, and CRC combining, Adler-32
updates and xxHash in `checksum`.

## Speed

<!-- speed: measured numbers go here before the 1.0 release -->
*Benchmarks are not published yet.*

## Documentation

- [Guides](docs/README.md): extracting safely, creating archives, the codecs,
  zip, compound files, Zstandard, errors and limits.
- [API reference](https://pkg.go.dev/recursiveai.org/go/onearchive)

The same family's library for .NET is
[onearchive-csharp](https://github.com/recursive-ai-oss/onearchive-csharp).

## Licence

MIT or Apache-2.0, at your choice ([MIT](LICENSE-MIT),
[Apache-2.0](LICENSE-APACHE)). See [third-party notices](THIRD-PARTY-NOTICES.md).
