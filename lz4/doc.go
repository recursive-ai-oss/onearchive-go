// Package lz4 reads and writes the LZ4 frame and block formats.
//
// Frames are the self-describing format that the lz4 tool writes: [NewReader],
// [NewWriter], [Compress] and [Decompress]. Blocks are the bare compressed
// data, whose sizes the caller keeps: [CompressBlock], [DecompressBlock] and
// the length-prefixed forms beside them.
//
// Levels follow the lz4 tool. 1, the default, is the fast compressor and 0
// means the same; a negative level -n trades size for speed as --fast=n does,
// down to [MinLevel]; 2 to 9 search harder; 10 to [MaxLevel] parse optimally.
//
// The compressed bytes depend only on the input, the options and the version of
// this library, never on how the input is split between writes. Where
// Flush is called is part of the format and does change them.
//
// The parts of a block are here too: BlockEncoder.AppendWindow and
// NewFastBlockEncoder find matches over a window of the caller's, and
// AppendSequence writes a block from matches of the caller's own.
package lz4
