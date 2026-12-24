package zstd

import (
	"errors"
	"io"

	"recursiveai.org/go/onearchive/internal/core"
)

// Errors shared by all onearchive packages; match them with errors.Is.
var (
	// ErrFormat: the data is not valid Zstandard, or is truncated.
	ErrFormat = core.ErrFormat
	// ErrChecksum: a content checksum does not match.
	ErrChecksum = core.ErrChecksum
	// ErrLimit: the input needs more than a configured limit allows.
	ErrLimit = core.ErrLimit
	// ErrDictionary: a frame needs a dictionary that was not supplied.
	ErrDictionary = core.ErrDictionary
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
	// DictionaryError matches ErrDictionary; its ID is the one the frame names.
	// Fields: Format, Entry, ID.
	DictionaryError = core.DictionaryError
	// Limits bounds what input may make a decoder do; each decoder says which fields it applies.
	//
	// Its fields, int64 unless noted: MaxEntries, MaxEntrySize, MaxTotalSize,
	// MaxExpansionRatio, MaxNameLength (int), MaxNameDepth (int),
	// MaxWindowSize and MaxMemory. In each, zero means the default and a
	// negative value no limit.
	Limits = core.Limits
)

// Unlimited, as the value of a limit, switches it off.
const Unlimited = core.Unlimited

var (
	errClosedReader = core.ClosedError("zstd: read from a closed Reader")
	errEarlyNext    = errors.New("zstd: Next before the end of the current frame")
)

func formatError(offset int64, expected string) error {
	return &FormatError{Format: "zstd", Offset: offset, Expected: expected}
}

func truncated(offset int64, expected string) error {
	return &FormatError{Format: "zstd", Offset: offset, Expected: expected, Err: io.ErrUnexpectedEOF}
}

func shift(err error, by int64) error {
	var f *FormatError
	if errors.As(err, &f) {
		f.Offset += by
	}
	return err
}
