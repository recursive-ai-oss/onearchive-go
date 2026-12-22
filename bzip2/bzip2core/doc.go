// Package bzip2core holds the parts bzip2 is made of, for programs that write
// their own variant of it: a compressor that chooses its blocks or tables
// differently, a tool that looks inside a stream, or a format that reuses the
// block sort. Package bzip2 is built on the same code; use it, not this
// package, to simply compress or decompress.
//
// There is no official specification of bzip2. The layout follows its public
// descriptions, and the choices the format leaves open are those measured from
// the bzip2 tool.
//
// The parts, in the order a compressor uses them:
//
//   - [RunEncoder] applies the first run-length stage and cuts blocks.
//   - [BlockSorter] computes the Burrows-Wheeler transform of a block.
//   - [BlockWriter] writes a sorted block: move-to-front, run symbols, code
//     tables and Huffman codes, using [MoveToFront] and [TableChooser].
//   - [UpdateCRC] and [CombineCRC] compute the checks.
//
// And for reading: [Table], [MoveToFront], [LinkRows] or [Inverse],
// [RunDecoder] and [Randomize]. [LengthBuilder] and [CanonicalCodes] build the
// codes on their own.
//
// No type here is safe for concurrent use. Nothing panics on bad data; a method
// that can be given something it cannot use says what it does instead.
package bzip2core
