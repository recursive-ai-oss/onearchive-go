// Package brotli reads and writes the Brotli compressed data format of RFC
// 7932, static dictionary included.
//
// Decompress and Compress work on whole slices and append to their destination.
// Reader and Writer stream, and can be reused with Reset. Quality runs from 0,
// fastest, to 11, smallest and the default.
// The parts the format is made of are public in package brotlicore.
//
// Compressed output depends only on the input, the options and where Flush is
// called: not on the machine, on how the input is divided among Write calls, or
// on what a reused encoder did before. It may change between versions of this
// module.
//
// A reader treats its input as hostile: it never produces more than its limits
// allow (see Limits), and damaged data gives an error matching ErrFormat.
// Large-window Brotli, an extension outside RFC 7932, is refused as invalid.
//
// The static dictionary, the word transformations and the context lookup tables
// are taken from RFC 7932; see THIRD-PARTY-NOTICES.md.
package brotli
