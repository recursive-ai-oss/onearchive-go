// Package onearchive reads archives and compressed files of many formats
// through one interface, and extracts them safely.
//
// Open finds the format from the content, falling back to the file name. It
// reads tar, zip, cpio, ar, ISO 9660, cabinet, RAR 5, 7z and compound files, behind gzip, bzip2, xz, lzip,
// LZ4, Zstandard, Brotli or LZMA where the format allows, and a single compressed file, which is an
// archive of one entry.
//
//	_, err := onearchive.Extract("backup.tar.gz", "out")
//
// Create makes a tar, zip, cpio, ar, ISO 9660, 7z or compound file, compressed or not, or one
// compressed file, from files, an fs.FS, bytes or readers:
//
//	w, err := onearchive.Create("backup.tar.gz")
//	// ... check err, defer w.Discard(), w.AddPath("photos", ""), w.Close()
//
// Archive.OpenName opens one entry, and Writer.Copy rewrites an entry with all
// that its format records:
//
//	for e, err := range a.Entries() {
//		// ... check err, then w.Copy(e)
//	}
//
// Extraction never writes outside the target directory unless options say so,
// and refuses what it cannot write safely with an UnsafePathError.
//
// Each codec and container also has its own package, with all its features.
// Their errors match the sentinels declared here: errors.Is(err, zip.ErrFormat)
// and errors.Is(err, onearchive.ErrFormat) agree.
//
// A reader of compressed or entry content that has a Close method may be closed
// from another goroutine while a Read or WriteTo of it is running, as net/http
// does with a request body: Close does not wait, and that call may still give
// data or an error. A second Close is harmless. After Close, a Read, WriteTo,
// ReadAt, Seek or Next returns an error matching fs.ErrClosed; a reader with a
// Reset method can be used again after Reset. Readers are otherwise not safe for
// concurrent use unless their documentation says so.
package onearchive
