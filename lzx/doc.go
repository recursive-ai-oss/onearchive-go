// Package lzx decodes LZX, the compression of Microsoft cabinet folders
// ([MS-PATCH] 2 without the parts that belong to LZX DELTA). There is no
// encoder.
//
// A stream is a sequence of frames, each of which decodes to FrameSize bytes
// except possibly the last. A cabinet keeps one frame in each data block; use a
// Decoder to decode them one at a time, or Decompress for frames laid end to
// end. The window size, 2^15 to 2^21 bytes, and the number of output bytes are
// not part of the stream and must be known.
//
// x86 call translation, when the stream says it was applied, is undone.
package lzx
