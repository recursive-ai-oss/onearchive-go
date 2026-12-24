// Package sevenziphook lets the root package ask a 7z reader what it would
// otherwise have to copy every folder to learn.
package sevenziphook

// Encrypted reports whether the folder of the given index, if reader, a
// *sevenzip.Reader, has one, is encrypted. Package sevenzip sets it.
var Encrypted func(reader any, folder int) bool
