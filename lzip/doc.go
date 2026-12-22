// Package lzip compresses and decompresses the lzip format (.lz): one or more
// members, each an LZMA stream with a CRC-32 and the sizes of its data.
//
// Input is treated as hostile: memory and output are bounded by the limits and
// every malformation is a typed error.
package lzip
