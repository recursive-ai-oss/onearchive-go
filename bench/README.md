# Benchmarks

Speed and output size of onearchive beside other Go compression and archive
libraries. This is a module of its own: the library has no dependencies.

    bench/run.sh list                      # the groups
    bench/run.sh @deflate                  # one group, three passes, silesia.tar
    bench/run.sh -n 1 '^zstd/compress/'    # a regular expression over row names
    bench/run.sh -s 300000 -n 1 @deflate   # a generated sample, to try the scripts

It needs Go 1.26 and, on the first run, the network: for the modules, the
Silesia corpus (68 MB, checked against its SHA-256) and the program that makes
the LZX stream. Results go to `bench/results` (`-o`): `results.md` and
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
- Competitors with assembly are built twice: with `noasm,purego`, which is what
  ours is judged against, and as they come.
- A compress row is met when some level of ours is at least as fast with output
  within 1% of the competitor's size; a decompress row when ours is as fast.

## Limits of the comparison

- No other Go library compresses Deflate64, PPMd or LZX, and only one other
  compresses 7z, at one setting.
- ulikunitz/xz has no levels: its dictionary size is varied. Its binary tree
  match finder is left out as too slow to time on the corpus.
- klauspost's dictionary builder and our trainer are judged by the size of
  held-out 4 KiB records compressed with our encoder at level 3.
- The LZX stream is made by kukrimate/lzx-go (GPL-2.0), installed and run as a
  program; nothing here imports it. kentalee/go-lzx is given its data blocks
  one at a time.
- ISO 9660, compound files, cpio, ar, cabinet and the checksums have no rows.
