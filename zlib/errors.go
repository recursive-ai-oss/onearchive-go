package zlib

import "recursiveai.org/go/onearchive/internal/core"

// Errors shared by all onearchive packages; match them with errors.Is.
var (
	// ErrFormat: the data is not valid for its format, or is truncated.
	ErrFormat = core.ErrFormat
	// ErrChecksum: content does not match its checksum or authentication code.
	ErrChecksum = core.ErrChecksum
	// ErrLimit: the input needs more than a configured limit allows.
	ErrLimit = core.ErrLimit
	// ErrDictionary: a preset dictionary is missing or wrong.
	ErrDictionary = core.ErrDictionary
)

// The typed errors behind the sentinels; get their details with errors.As.
type (
	// FormatError matches ErrFormat, and io.ErrUnexpectedEOF for truncated
	// data. Fields: Format, Entry, Offset (-1 if unknown), Expected, Err.
	FormatError = core.FormatError
	// ChecksumError matches ErrChecksum. Fields: Format, Entry, Offset (-1 if
	// unknown), Checksum.
	ChecksumError = core.ChecksumError
	// LimitError matches ErrLimit. Fields: Format, Entry, Limit (the field or
	// option name), Max, Value.
	LimitError = core.LimitError
	// DictionaryError matches ErrDictionary. Fields: Format, ID (the Adler-32
	// of the dictionary the stream was compressed with).
	DictionaryError = core.DictionaryError
)

// Limits bounds what input may make a reader do. A reader of this package
// applies MaxTotalSize (default 1 GiB, counted over everything read since
// NewReader or Reset, or by one Decompress) and, only if it is set,
// MaxExpansionRatio: Deflate itself expands up to about 1032 times. In every field zero means the
// default and a negative value, such as Unlimited, means no limit.
// Zero is never a bound itself: the smallest limit is 1.
//
// Its fields, int64 unless noted: MaxEntries, MaxEntrySize, MaxTotalSize,
// MaxExpansionRatio, MaxNameLength (int), MaxNameDepth (int), MaxWindowSize
// and MaxMemory.
type Limits = core.Limits

// Unlimited, as the value of a limit, switches it off.
const Unlimited = core.Unlimited
