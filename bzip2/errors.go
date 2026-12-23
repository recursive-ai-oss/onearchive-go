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
	// Fields: Format, Entry, Offset (-1 if unknown), Expected, Err.
	FormatError = core.FormatError
	// ChecksumError matches ErrChecksum.
	// Fields: Format, Entry, Offset (-1 if unknown), Checksum.
	ChecksumError = core.ChecksumError
	// LimitError matches ErrLimit.
	// Fields: Format, Entry, Limit (the field or option name), Max, Value.
	LimitError = core.LimitError
	// Limits bounds what input may make a reader do; see WithLimits.
	//
	// Its fields, int64 unless noted: MaxEntries, MaxEntrySize, MaxTotalSize,
	// MaxExpansionRatio, MaxNameLength (int), MaxNameDepth (int),
	// MaxWindowSize and MaxMemory. In each, zero means the default and a
	// negative value no limit.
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
