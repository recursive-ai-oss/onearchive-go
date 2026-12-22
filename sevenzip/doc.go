// Package sevenzip reads and writes 7z archives, as 7zFormat.txt and Methods.txt
// of the 7-Zip documentation describe them, with AES-256 encryption.
//
// # Reading
//
// A Reader needs io.ReaderAt and the size, because the header of a 7z archive is
// at its end. It reads the whole header when it is made, checks every count,
// size and coder graph, and applies the limits; file content is decoded only
// when asked for.
//
// Files are stored in folders: runs of content compressed as one stream (a
// "solid block"). Reading a file decodes its folder from the start up to the
// end of the file. The Reader keeps up to two idle decoders, so opening the
// files of a folder in order decodes the folder once. A Reader and its entries
// may be used from several goroutines; each open file has its own decoder.
//
// Content is decoded for the methods Copy, LZMA, LZMA2, Deflate, Deflate64,
// BZip2, PPMd (variant H) and Zstandard, with the Delta filter, the branch filters and
// AES-256. Other methods, the four-stream BCJ2 filter among them, are listed
// but opening their content is an UnsupportedError.
//
// # Writing
//
// A Writer takes entries in the order they are to be stored and writes the
// header on Close. The same entries and options give the same bytes, except
// that an encrypted archive takes random initialisation vectors from
// crypto/rand (see WithRandom). Nothing is taken from the clock or the host.
//
// # Encryption
//
// 7z stores no password verifier. A wrong password shows only as content that
// does not decode or does not match its checksum, which is reported as a
// PasswordError; damage to encrypted data cannot be told apart from it.
//
// Names are reported as stored, and nothing is applied to the file system. Only
// OpenFile touches the file system.
package sevenzip
