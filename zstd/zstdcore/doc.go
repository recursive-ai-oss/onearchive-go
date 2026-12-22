// Package zstdcore holds the parts Zstandard (RFC 8878) is made of, for
// programs that write their own variant of it: a parser that chooses its own
// matches, a container with its own framing, or a tool that needs to see inside
// a frame. Package zstd is built on the same code; use it, not this package, to
// simply compress or decompress.
//
// The parts, in the order a compressor uses them:
//
//   - [LevelParameters] gives the settings of a level.
//   - [LongMatcher] finds repeats far back, and [MatchFinder] makes a [Block]
//     of the literals and sequences of each piece of the input.
//   - [AppendFrameHeader] starts a frame, and [BlockWriter] writes its blocks.
//
// And for reading a frame, or building one by hand: [BlockDecoder],
// [ParseEntropy], [SequenceDecoder], [Repeats], the bit readers [BitReader] and
// [ReverseBitReader], the FSE tables [Table] and [EncodingTable], the Huffman
// tables [HuffmanTable] and [HuffmanEncodingTable], and the code tables of the
// sequence alphabets.
//
// For the seekable format, [SeekTableBuilder] writes the seek table of frames
// written some other way, and [ReadSeekFooter] and [ParseSeekTable] read one.
//
// No type here is safe for concurrent use, except [Entropy] and [SeekTable]. Nothing panics on
// bad data; a method that can be given something it cannot use says what it
// does instead.
package zstdcore
