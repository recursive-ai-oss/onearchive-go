// Package zstd reads and writes the Zstandard format of RFC 8878.
//
// [Compress] and [Decompress] work on byte slices; [NewWriter] and [NewReader]
// on streams. A stream of frames, with skippable frames among them, decodes as
// the concatenation of their content. [ParseHeader] describes a frame without
// decoding it, and a [Dictionary] holds the data that frames of small inputs
// refer to.
//
// [WithLongDistance] finds repeats far back in long content, [WithJobSize]
// compresses on several processors, [NewSeekableWriter] and
// [NewSeekableReader] give files that can be read from any offset, and [Train]
// makes a dictionary from samples.
//
// The parts the format is made of, for writing a parser or a container of
// one's own, are in package zstdcore.
//
// A decoder refuses a frame that declares a window over 128 MiB, and output over
// 1 GiB, unless [WithLimits] allows more.
package zstd
