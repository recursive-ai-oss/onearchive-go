package core

import (
	"io"
	"slices"
)

// ReadFullAt fills b from offset off of r; a file that ends early is a
// FormatError of format.
func ReadFullAt(format string, r io.ReaderAt, b []byte, off int64) error {
	n, err := r.ReadAt(b, off)
	if n == len(b) {
		return nil
	}
	if err == nil || err == io.EOF {
		return &FormatError{Format: format, Offset: off + int64(n), Expected: "more of the file", Err: io.ErrUnexpectedEOF}
	}
	return err
}

// ReadSection reads n bytes at off, allocating as they arrive.
func ReadSection(format string, r io.ReaderAt, off, n int64) ([]byte, error) {
	const chunk = 1 << 20
	var b []byte
	for int64(len(b)) < n {
		k := int(min(n-int64(len(b)), int64(max(chunk, len(b)))))
		b = slices.Grow(b, k)
		if err := ReadFullAt(format, r, b[len(b):len(b)+k], off+int64(len(b))); err != nil {
			return nil, err
		}
		b = b[:len(b)+k]
	}
	return b, nil
}
