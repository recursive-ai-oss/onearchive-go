// Package bzip2 reads and writes the bzip2 format.
//
// [NewReader] and [NewWriter] stream; [Decompress] and [Compress] work on byte
// slices. A reader takes concatenated streams as one, as the bzip2 tool does,
// and reads the blocks that versions of that tool before 0.9.5 could write
// ("randomised" blocks).
//
// A level from 1 to 9 is the block size in units of 100,000 bytes, as with the
// tool. Larger blocks compress better and need more memory on both sides: a
// writer about 25 bytes and a reader 4 bytes for every byte of a block.
//
// The compressed bytes depend only on the input, the options and the version of
// this library, never on how the input is split between writes. Compression
// uses one goroutine, and its time is linear in the input, however repetitive.
//
// The parts it is built from are in package bzip2core.
package bzip2
