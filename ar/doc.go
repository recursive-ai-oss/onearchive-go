// Package ar reads and writes Unix ar archives, the format of static libraries
// and Debian packages, in its common form and with the GNU and BSD conventions
// for long names (ar(5), deb(5)). Thin archives are recognised and refused.
//
// A Reader goes forward through any io.Reader. When the input is also an
// io.ReaderAt and an io.Seeker, such as a file or a bytes.Reader, content that
// is not read is passed over by seeking and entries can be opened in any order.
//
// A Writer writes the GNU form by default. The same entries and options give
// the same bytes; nothing is taken from the clock or the host.
//
// Names are reported as stored, and nothing is applied to the file system: a
// name such as "../x" is returned as it is. Only OpenFile touches the file
// system.
package ar
