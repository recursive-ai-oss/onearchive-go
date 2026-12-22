// Package cpio reads and writes cpio archives in the three portable forms: the
// "new ASCII" form (newc) and its variant with a content sum (crc) of the GNU
// cpio manual, and the portable form of POSIX pax (odc). The old binary form is
// recognised and refused.
//
// A Reader goes forward through any io.Reader. When the input is also an
// io.ReaderAt and an io.Seeker, such as a file or a bytes.Reader, content that
// is not read is passed over by seeking, entries can be opened in any order,
// and hard-linked names stored without data are given their content.
//
// A Writer writes newc by default. The same entries and options give the same
// bytes; nothing is taken from the clock or the host.
//
// Names are reported as stored, and nothing is applied to the file system: a
// name such as "../x" is returned as it is. Only OpenFile touches the file
// system.
package cpio
