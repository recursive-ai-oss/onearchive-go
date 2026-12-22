// Package iso9660 reads and writes ISO 9660 images (ECMA-119) with the Joliet
// extension for Unicode names and the Rock Ridge extension (IEEE P1281 and
// P1282) for POSIX names, modes, owners, times, links and devices.
//
// A Reader reads the whole directory tree when it is made, checks every extent
// against the image and applies the limits; file content is read only when
// asked for. A Reader and its entries may be used from several goroutines.
//
// A Writer takes files and directories in any order and writes the image when
// closed. The same entries and options give the same bytes; nothing is taken
// from the clock or the host.
//
// Names are reported as stored, and nothing is applied to the file system. Only
// OpenFile touches the file system.
package iso9660
