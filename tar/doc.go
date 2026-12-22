// Package tar reads and writes tar archives: V7, ustar, pax (POSIX
// IEEE 1003.1) and GNU, including GNU long names, base-256 numbers and every
// form of GNU sparse file.
//
// A Reader goes forward through any io.Reader. When the input is also an
// io.ReaderAt and an io.Seeker, such as a file or a bytes.Reader, content that
// is not read is passed over by seeking and entries can be opened in any order.
//
// A Writer writes pax (the default) or ustar. The same entries and options give
// the same bytes; nothing is taken from the clock or the host.
//
// Names are reported as stored, and nothing is applied to the file system: a
// name such as "../x" is returned as it is. Only OpenFile touches the file
// system.
//
// tar has no compression of its own; wrap the input or output in a compressor
// for .tar.gz and the like.
package tar
