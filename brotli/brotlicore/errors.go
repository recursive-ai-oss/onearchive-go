package brotlicore

import "recursiveai.org/go/onearchive/internal/core"

// ErrFormat: the data is not valid Brotli. Match it with errors.Is.
var ErrFormat = core.ErrFormat

// FormatError matches ErrFormat; get its details with errors.As.
type FormatError = core.FormatError

func invalid(expected string) error {
	return &FormatError{Format: "brotli", Offset: -1, Expected: expected}
}
