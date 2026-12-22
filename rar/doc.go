// Package rar reads the RAR 5 archive container, as RARLAB's "RAR 5.0 archive
// format" technote describes it: it lists entries with their metadata and reads
// the content of stored entries, verifying CRC-32 and BLAKE2sp.
//
// Compressed entries are listed and cannot be read; reading one, an encrypted
// entry, an archive with encrypted headers or a RAR 4 archive gives a
// *KindError, which matches ErrUnsupported. There is no writer.
//
// A Reader goes forward through any io.Reader. When the input is also an
// io.ReaderAt and an io.Seeker, such as a file or a bytes.Reader, data that is
// not read is passed over by seeking, and entries that are whole in one volume
// can be opened in any order.
//
// Names and link targets are reported as the archive states them, and nothing is
// applied to the file system. Only OpenFile touches the file system.
package rar
