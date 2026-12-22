// Package flatecore holds the parts Deflate (RFC 1951) is made of, for programs
// that write their own variant of it: an optimiser that chooses its own matches
// and blocks, a container with its own framing, or a decoder that needs to see
// inside a stream. Package flate is built on the same code; use it, not this
// package, to simply compress or decompress.
//
// The parts, in the order a compressor uses them:
//
//   - [HashChain] and [BinaryTree] find earlier repeats of the input.
//   - [Block] collects the literals and matches chosen for one block.
//   - [Splitter] says when the data has changed enough to end a block.
//   - [BlockWriter] writes a block stored, with the fixed codes or with codes
//     of its own, whichever is asked for or smallest.
//
// And for reading a stream, or building one by hand: [BitReader], [Table],
// [LengthBuilder], [CanonicalCodes] and the constant tables.
//
// No type here is safe for concurrent use. Nothing panics on bad data; a method
// that can be given something it cannot use says what it does instead.
package flatecore
