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
	FormatError = core.FormatError
	// ChecksumError matches ErrChecksum.
	ChecksumError = core.ChecksumError
	// LimitError matches ErrLimit.
	LimitError = core.LimitError
	// DictionaryError matches ErrDictionary; its ID is the one the frame names.
	DictionaryError = core.DictionaryError
	// Limits bounds what input may make a decoder do; see the field docs.
	Limits = core.Limits
)

// Unlimited, as the value of a limit, switches it off.
const Unlimited = core.Unlimited

var errClosedReader = errors.New("zstd: read from a closed Reader")

func formatError(offset int64, expected string) error {
	return &FormatError{Format: "zstd", Offset: offset, Expected: expected}
}

func truncated(offset int64, expected string) error {
	return &FormatError{Format: "zstd", Offset: offset, Expected: expected, Err: io.ErrUnexpectedEOF}
}

// corrupt is a FormatError whose offset is relative to the part being parsed;
// shift moves it to the offset in the input.
func corrupt(offset int, expected string) error {
	return &FormatError{Format: "zstd", Offset: int64(offset), Expected: expected}
}

func shift(err error, by int64) error {
	var f *FormatError
	if errors.As(err, &f) {
		f.Offset += by
	}
	return err
}
