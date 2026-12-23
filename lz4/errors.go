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
	// Fields: Format, Entry, Offset (-1 if unknown), Expected, Err.
	FormatError = core.FormatError
	// ChecksumError matches ErrChecksum.
	// Fields: Format, Entry, Offset (-1 if unknown), Checksum.
	ChecksumError = core.ChecksumError
	// LimitError matches ErrLimit.
	// Fields: Format, Entry, Limit (the field or option name), Max, Value.
	LimitError = core.LimitError
	// DictionaryError matches ErrDictionary.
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

func formatError(offset int64, expected string) error {
	return &FormatError{Format: "lz4", Offset: offset, Expected: expected}
}

func checksumError(offset int64, which string) error {
	return &ChecksumError{Format: "lz4", Offset: offset, Checksum: which + " checksum"}
}

func levelError(level int) error {
	return core.Invalid(errors.New("lz4: invalid compression level " + strconv.Itoa(level)))
}
