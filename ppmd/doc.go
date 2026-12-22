// Package ppmd compresses and decompresses PPMd data: variant H, which 7z uses
// (coder 03 04 01), and variant I revision 1, which zip uses (method 98,
// APPNOTE 5.10).
//
// PPMd data has no header of its own. The decoder must be given the variant,
// model order, model memory and, for variant I, restore method that the encoder
// used: a [Params] value. Containers carry them as 7z coder properties
// ([ParseProperties]) or as the two-byte header of a zip entry
// ([ParseZipHeader]). The data may end with an end marker; where it does not,
// the decoder must also be told the size of the content.
//
// The model takes as much memory as Params.Memory says, on both sides. Readers
// refuse more than Limits.MaxMemory (default 256 MiB) before allocating it.
// The format has no checksum: damaged data may decode to wrong bytes without an
// error.
//
// For a format that puts PPMd symbols among its own decisions, SymbolEncoder
// and SymbolDecoder code one byte at a time.
//
// # Origin
//
// The model and coders are written for Go from public-domain sources, which
// define the format: Dmitry Shkarin's PPMd var.H (2001) and var.I rev. 1
// (2002), Dmitry Subbotin's carry-less range coder (1999), and Igor Pavlov's C
// version of variant H in the LZMA SDK. See THIRD-PARTY-NOTICES.md.
package ppmd
