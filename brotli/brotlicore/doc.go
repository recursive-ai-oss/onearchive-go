// Package brotlicore holds the parts Brotli (RFC 7932) is made of, for programs
// that write their own variant of it: an encoder that chooses its own codes and
// meta-blocks, a format that borrows the entropy coding or the dictionary, or a
// tool that needs to see inside a stream. Package brotli is built on the same
// code; use it, not this package, to simply compress or decompress.
//
// For writing: [LengthBuilder] chooses code lengths, [CanonicalCodes] turns them
// into codes, and [BitWriter] writes bits and the description of a code. For
// reading: [BitReader] and [Table]. The static dictionary and its word
// transformations are [Dictionary], [Word], [LookupTransform] and
// [AppendTransform].
//
// No type here is safe for concurrent use. Nothing panics on bad data; a method
// that can be given something it cannot use says what it does instead.
package brotlicore
