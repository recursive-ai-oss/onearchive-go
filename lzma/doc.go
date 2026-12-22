// Package lzma compresses and decompresses LZMA data, in the .lzma file format or as a
// bare stream whose properties travel separately, and LZMA2 chunk sequences.
// Input is treated as hostile: memory and output are bounded by the limits and
// every malformation is a typed error.
//
// The parts these are built from are in package lzmacore.
package lzma
