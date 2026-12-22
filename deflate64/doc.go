// Package deflate64 reads and writes raw Deflate64 streams, compression method
// 9 of zip ("Enhanced Deflating").
//
// Deflate64 is Deflate (RFC 1951) with a 64 KiB window, matches of up to 65,538
// bytes and two more distance codes. It has no wrapper and no checksum of its
// own. [NewReader] and [NewWriter] stream; [Decompress] and [Compress] work on
// byte slices.
//
// Levels run from 0, which stores, to 9. The compressed bytes depend only on the
// input, the level, where Flush is called and the version of this library.
package deflate64
