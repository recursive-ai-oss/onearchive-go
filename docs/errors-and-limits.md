# Errors and limits

## Errors

Every package's errors match the same sentinels, so
`errors.Is(err, onearchive.ErrFormat)` and `errors.Is(err, zip.ErrFormat)` agree.
Each package declares the ones it can return.

| Sentinel | Meaning | Detail type, for `errors.As` |
|---|---|---|
| `ErrFormat` | the data is not valid | `FormatError`: `Format`, `Entry`, `Offset`, `Expected`, `Err` |
| `ErrChecksum` | content does not match its checksum | `ChecksumError`: `Format`, `Entry`, `Offset`, `Checksum` |
| `ErrLimit` | a limit was passed | `LimitError`: `Format`, `Entry`, `Limit`, `Max`, `Value` |
| `ErrPassword` | password missing or wrong | `PasswordError`: `Format`, `Entry`, `Wrong` |
| `ErrUnsupported` | valid data using a feature that isn't implemented | `UnsupportedError`: `Format`, `Entry`, `Feature` |
| `ErrUnsafePath` | extraction refused an entry | `UnsafePathError`: `Format`, `Entry`, `Rule` |
| `ErrDictionary` | dictionary missing or wrong | `DictionaryError`: `Format`, `Entry`, `ID` |
| `ErrHeader` | a writer refused something and is still usable | |

Input that ends early is a `FormatError` that also matches
`io.ErrUnexpectedEOF`. A wrong
setting is an error matching `fs.ErrInvalid`, never quietly corrected.

```go
_, err := gzip.Decompress(nil, []byte("this is not gzip data"))
var bad *gzip.FormatError
if errors.As(err, &bad) {
	fmt.Println(bad.Format, errors.Is(err, onearchive.ErrFormat))
}
```

A panic or a hang on any input is a bug.

## Limits

One `Limits` struct serves every package. In each field zero means the default
and `Unlimited` means none. A decoder or reader uses the fields that apply to it.

| Field | Bounds | Default |
|---|---|---|
| `MaxEntries` | entries in an archive | 100,000 |
| `MaxEntrySize` | one entry, expanded | only `MaxTotalSize` |
| `MaxTotalSize` | all output together | 1 GiB |
| `MaxExpansionRatio` | output per byte of input, past 32 MiB | 1000 where it applies, see below |
| `MaxNameLength`, `MaxNameDepth` | an entry's name | 4096 bytes, 64 components |
| `MaxWindowSize` | a decoder's window or dictionary | see below |
| `MaxMemory` | model memory the input asks for (PPMd) | 256 MiB |

`MaxMemory` applies to each open reader, so many PPMd entries held open at once
can together reserve a multiple of it.

Some archives ask for work that no entry's size shows. It is counted
separately from the content, against the same limits:

| Format | What counts | Limit |
|---|---|---|
| cabinet | output decompressed only to skip it, or again because of the listed order; 32 times each byte of compressed data read again, once that exceeds 4 times the cabinet's size | `MaxTotalSize` |
| 7z | what a chain of coders passes between them beyond the folder's content, or, 32 times, beyond its packed size if the next coder decompresses it | `MaxTotalSize` |
| tar | extended headers and sparse maps: the first 2048 bytes of each entry are free, every byte beyond counts 4 times | `MaxTotalSize` |
| extraction | directories made only because an entry's path needs them | `MaxEntries` |

Ordinary archives stay far below these.

The limits bound sizes, not time. How long an archive that expands to the full
1 GiB takes depends on its method: under 3 seconds for most, but up to about 17
for bzip2 and 18 for PPMd on a desktop processor from 2023. Lower
`MaxTotalSize`, or use a context with a deadline, where that is too long.

The ratio applies by default to compressed archives, zip entries and LZ4 frames.
Codecs whose formats can legitimately expand further, such as `flate`, `zstd`,
`brotli`, `bzip2` and `xz`, apply it only when you set it.

Default windows: 128 MiB for Zstandard, LZMA, xz, lzip and 7z, wherever they
are opened (zip entries included), enough
for what every level of this module writes. A longer window that you asked for
when compressing needs a larger `MaxWindowSize` to read, and output over 1 GiB
needs a larger `MaxTotalSize`.

```go
packed, err := zstd.Compress(nil, make([]byte, 1<<20), 3)
if err != nil {
	log.Fatal(err)
}
_, err = zstd.Decompress(nil, packed, zstd.WithLimits(zstd.Limits{MaxTotalSize: 1000}))
var over *zstd.LimitError
if errors.As(err, &over) {
	fmt.Println(over.Limit, over.Max)
}
```

Some formats have bounds of their own as reader options, such as
`zip.WithMaxDirectorySize`.
