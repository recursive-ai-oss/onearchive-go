package lzmacore

import "recursiveai.org/go/onearchive/internal/core"

// The errors, shared with every onearchive package.
var ErrFormat = core.ErrFormat

// FormatError is the detail behind ErrFormat.
// Fields: Format, Entry, Offset (-1 if unknown), Expected, Err.
type FormatError = core.FormatError
