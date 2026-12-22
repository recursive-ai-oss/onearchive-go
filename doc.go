// Package onearchive reads and writes compressed data and archives in pure Go.
//
// Each codec and container has its own package. Their errors match the
// sentinels declared here: errors.Is(err, zip.ErrFormat) and
// errors.Is(err, onearchive.ErrFormat) agree.
package onearchive
