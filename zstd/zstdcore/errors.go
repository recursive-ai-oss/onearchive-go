package zstdcore

import (
	"errors"
	"io"

	"recursiveai.org/go/onearchive/internal/core"
)

// ErrFormat: the data is not valid Zstandard, or is truncated. It is the value
// package zstd has.
var ErrFormat = core.ErrFormat

// FormatError matches ErrFormat, and io.ErrUnexpectedEOF for truncated data.
// Its offset is relative to the bytes of the call that returned it.
// Fields: Format, Entry, Offset (-1 if unknown), Expected, Err.
type FormatError = core.FormatError

func corrupt(offset int, expected string) error {
	return &FormatError{Format: "zstd", Offset: int64(offset), Expected: expected}
}

func truncated(offset int, expected string) error {
	return &FormatError{Format: "zstd", Offset: int64(offset), Expected: expected, Err: io.ErrUnexpectedEOF}
}

func shift(err error, by int) error {
	var f *FormatError
	if errors.As(err, &f) {
		f.Offset += int64(by)
	}
	return err
}
