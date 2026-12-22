package lz4

import (
	"errors"
	"strconv"

	"recursiveai.org/go/onearchive/internal/core"
)

// Errors shared by all onearchive packages; match them with errors.Is.
var (
	// ErrFormat: the data is not valid LZ4, or is truncated.
	ErrFormat = core.ErrFormat
	// ErrChecksum: a header, block or content checksum does not match.
	ErrChecksum = core.ErrChecksum
	// ErrLimit: the input needs more than a configured limit allows.
	ErrLimit = core.ErrLimit
	// ErrDictionary: a frame needs a dictionary that was not supplied.
	ErrDictionary = core.ErrDictionary
)

// ErrContentSize reports that the input of a Writer or of Compress does not
// have the length declared with WithContentSize.
var ErrContentSize = errors.New("lz4: input length differs from the declared content size")

// The typed errors behind the sentinels; get their details with errors.As.
type (
	// FormatError matches ErrFormat.
	FormatError = core.FormatError
	// ChecksumError matches ErrChecksum.
	ChecksumError = core.ChecksumError
	// LimitError matches ErrLimit.
	LimitError = core.LimitError
	// DictionaryError matches ErrDictionary.
	DictionaryError = core.DictionaryError
	// Limits bounds what input may make a decoder do; see the field docs.
	Limits = core.Limits
)

// Unlimited, as the value of a limit, switches it off.
const Unlimited = core.Unlimited

func formatError(offset int64, expected string) error {
	return &FormatError{Format: "lz4", Offset: offset, Expected: expected}
}

func checksumError(offset int64, which string) error {
	return &ChecksumError{Format: "lz4", Offset: offset, Checksum: which + " checksum"}
}

func levelError(level int) error {
	return errors.New("lz4: invalid compression level " + strconv.Itoa(level))
}
