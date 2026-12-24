# Benchmarks

Speed and output size of onearchive beside other Go compression and archive
libraries. This is a module of its own: the library has no dependencies.

    bench/run.sh list                      # the groups
    bench/run.sh @deflate                  # one group, three passes, silesia.tar
    bench/run.sh -n 1 '^zstd/compress/'    # a regular expression over row names
    bench/run.sh -s 300000 -n 1 @deflate   # a generated sample, to try the scripts

It needs Go 1.26 and, on the first run, the network: for the modules, the NuGet
packages, the Silesia corpus (68 MB, checked against its SHA-256) and the
program that makes the LZX stream. Results go to `bench/results` (`-o`): `results.md` and
`results.json` cover every run in that folder, so groups can be measured one at
a time. Use a new folder when the sources change.

## What is measured

- A row is named `group/op/implementation/level`. Compress and write rows run
  every level of ours and the fastest, default and maximum setting of each
  competitor. Decompress and read rows give every implementation the same stream.
- Each row is checked before it is timed, on the first 256 KiB, and its timed
  output is checked afterwards: ours is decoded by another library where one
  can, and theirs by ours.
- The streaming writers and readers are timed, reset between uses where they can
  be, and the one-shot functions in the `-oneshot` rows. Rows run on one CPU;
  the `-parallel` groups use all of them.
- Competitors whose default build differs (assembly, or `unsafe` loads) are built twice: with `noasm,purego`, which is what
  ours is judged against, and as they come.
- A compress row is met when some level of ours is at least as fast with output
  within 1% of the competitor's size; a decompress row when ours is as fast.

## The C# baseline

For some formats no Go library does the same work. There the baseline is the
published C# libraries, `RecursiveAI.OneCompress` and `RecursiveAI.OneArchive`
1.2.2 from nuget.org, run in the same pass on the same input, in rows named
`onearchive-csharp`. They are judged by the rule above. They need a .NET SDK of
version 10 or later (`dotnet` on the path, or `BENCH_DOTNET`); without one they
are left out and the report says so.

The program in `csharp/` runs one row per process, limited to one processor
(`DOTNET_PROCESSOR_COUNT=1`, workstation collector, not concurrent). Before it is
timed it runs the row on a small input until tiered compilation has recompiled
the hot code, and that output is checked by the Go side; the timed output is
checked too. It times each operation itself, so passing files to it is not
counted. Both sides keep their output buffers.

| rows | settings on both sides |
|---|---|
| `deflate64/compress` | levels 0 to 9 |
| `ppmd` (variant H), `ppmd-i` (variant I) | compress levels 1 to 9 and decompress the level 5 stream of ours, with the same order, model memory and restore method; end marker on I only |
| `7z/write` | levels 1 to 9, which mean the same dictionary and match finder in both; LZMA2, solid with 2 GiB blocks, automatic filter, encoded header |
| `zstd/train` | 112640-byte dictionaries from the same records, one worker; `search` is the default FastCover parameter search of each, `fixed` is segments of 256 bytes and d-mers of 8 |
| `lzx/decompress` | the same stream, window 2^21, decoded frame by frame |

## Limits of the comparison

- No other Go library compresses Deflate64 or PPMd, only one other compresses
  7z, at one setting, and the PPMd decoder compared reads variant H only.
- ulikunitz/xz has no levels: its dictionary size is varied. Its binary tree
  match finder is left out as too slow to time on the corpus.
- klauspost's dictionary builder and our trainer are judged by the size of
  held-out 4 KiB records compressed with our encoder at level 3.
- The LZX stream is made by kukrimate/lzx-go (GPL-2.0), installed and run as a
  program; nothing here imports it. kentalee/go-lzx is given its data blocks
  one at a time.
- ISO 9660, compound files, cpio, ar, cabinet and the checksums have no rows.
