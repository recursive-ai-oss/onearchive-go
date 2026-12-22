package bzip2

import (
	"io"

	"recursiveai.org/go/onearchive/internal/core"
)

// Errors shared by all onearchive packages; match them with errors.Is.
var (
	// ErrFormat: the data is not valid bzip2, or is truncated.
	ErrFormat = core.ErrFormat
	// ErrChecksum: a block or stream CRC does not match.
	ErrChecksum = core.ErrChecksum
	// ErrLimit: the input needs more than a configured limit allows.
	ErrLimit = core.ErrLimit
)

// The typed errors behind the sentinels; get their details with errors.As.
type (
	// FormatError matches ErrFormat, and io.ErrUnexpectedEOF for truncated
	// data.
	FormatError = core.FormatError
	// ChecksumError matches ErrChecksum.
	ChecksumError = core.ChecksumError
	// LimitError matches ErrLimit.
	LimitError = core.LimitError
	// Limits bounds what input may make a reader do; see WithLimits.
	Limits = core.Limits
)

// Unlimited, as the value of a limit, switches it off.
const Unlimited = core.Unlimited

func formatError(offset int64, expected string) error {
	return &FormatError{Format: "bzip2", Offset: offset, Expected: expected}
}

func truncatedError(offset int64, expected string) error {
	return &FormatError{Format: "bzip2", Offset: offset, Expected: expected, Err: io.ErrUnexpectedEOF}
}
