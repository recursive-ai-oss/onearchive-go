package onearchive

import (
	"path/filepath"
	"slices"
	"strings"
)

// Detect tells what data that starts with head is. Data that is compressed
// gives FormatUnknown and its compression: what it holds is only seen by
// opening it. 512 bytes are enough for every format but an ISO 9660 image,
// which takes 32774; fewer may do. Brotli and LZMA have no magic number and are
// not recognised.
func Detect(head []byte) (Format, Compression) {
	if c := codecFor(head); c != nil {
		return FormatUnknown, c.id
	}
	if c := containerByContent(head); c != nil {
		return c.format, NoCompression
	}
	return FormatUnknown, NoCompression
}

// DetectName tells what a file of this name should be, from its extensions:
// "a.tar.gz" is a gzipped tar, "a.txt.gz" a single gzipped file, and a name
// that says nothing gives FormatUnknown and NoCompression. Case is ignored.
func DetectName(name string) (Format, Compression) {
	rest, ext := splitName(filepath.Base(name))
	comp := NoCompression
	if ext != "" {
		c := codecByExtension(ext)
		if c == nil {
			return FormatUnknown, NoCompression
		}
		comp = c.id
	}
	last := strings.ToLower(extension(rest))
	for _, c := range containers {
		if slices.Contains(c.extensions, last) {
			return c.format, comp
		}
	}
	if comp != NoCompression {
		return FormatSingle, comp
	}
	return FormatUnknown, comp
}
