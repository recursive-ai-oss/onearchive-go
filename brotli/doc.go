// Package brotli reads and writes the Brotli compressed data format of RFC
// 7932, static dictionary included.
//
// Decompress and Compress work on whole slices and append to their destination.
// Reader and Writer stream, and can be reused with Reset.
//
// A reader treats its input as hostile: it never produces more than its limits
// allow (see Limits), and damaged data gives an error matching ErrFormat.
// Large-window Brotli, an extension outside RFC 7932, is refused as invalid.
//
// The static dictionary, the word transformations and the context lookup tables
// are taken from RFC 7932; see THIRD-PARTY-NOTICES.md.
package brotli
