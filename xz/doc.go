// Package xz compresses and decompresses the .xz format: LZMA2 in blocks, each
// with an integrity check and optionally behind branch or Delta filters, with an
// index of the blocks at the end of every stream.
//
// Input is treated as hostile: memory and output are bounded by the limits and
// every malformation is a typed error.
package xz
