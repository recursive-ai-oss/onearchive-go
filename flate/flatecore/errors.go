package flatecore

import "recursiveai.org/go/onearchive/internal/core"

// ErrFormat: the data is not valid Deflate. Match it with errors.Is.
var ErrFormat = core.ErrFormat

// FormatError matches ErrFormat; get its details with errors.As.
type FormatError = core.FormatError

func invalid(expected string) error {
	return &FormatError{Format: "deflate", Offset: -1, Expected: expected}
}
