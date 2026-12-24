# Changelog

## 1.0.0 (2026-12-24)

The first release.

- Reads and writes zip (with ZIP64), tar, 7z, cpio, ar, ISO 9660 and compound
  files; reads cabinet files, and lists RAR 5 archives and reads their stored
  entries. Compressed RAR entries are not supported.
- Compresses and decompresses Deflate, zlib, gzip, Deflate64, Zstandard (with
  dictionaries, training and seekable files), LZ4, Brotli, bzip2, LZMA, LZMA2,
  xz, lzip and PPMd; decompresses LZX. Branch and Delta filters and checksums.
- One interface to open, extract and create archives, single compressed files
  and compressed tars, with the format recognised from the content.
- Extraction that stays inside its target by default, with limits on entry
  count, size, expansion ratio, names and the work an archive can ask for.
- AES encryption for zip and 7z; recovery of damaged zips and compound files.
- Low-level packages for the parts of Deflate, Zstandard, LZMA, Brotli and
  bzip2.
- Pure Go with no dependencies; Go 1.24 or later.
