// Package onearchive reads archives and compressed files of many formats
// through one interface, and extracts them safely.
//
// Open finds the format from the content, falling back to the file name. It
// reads tar, zip, cpio, ar and compound files, behind gzip, bzip2, LZ4 or
// Zstandard where the format allows, and a single compressed file, which is an
// archive of one entry.
//
//	_, err := onearchive.Extract("backup.tar.gz", "out")
//
// Extraction never writes outside the target directory unless options say so,
// and refuses what it cannot write safely with an UnsafePathError.
//
// Each codec and container also has its own package, with all its features.
// Their errors match the sentinels declared here: errors.Is(err, zip.ErrFormat)
// and errors.Is(err, onearchive.ErrFormat) agree.
package onearchive
