package brotli

import "recursiveai.org/go/onearchive/internal/core"

// format names this package in errors.
const format = "brotli"

// Errors shared by all onearchive packages; match them with errors.Is.
var (
	// ErrFormat: the data is not valid for its format, or is truncated.
	ErrFormat = core.ErrFormat
	// ErrLimit: the input needs more than a configured limit allows.
	ErrLimit = core.ErrLimit
)

// The typed errors behind the sentinels; get their details with errors.As.
type (
	// FormatError matches ErrFormat, and io.ErrUnexpectedEOF for truncated
	// data. Fields: Format, Entry, Offset (-1 if unknown), Expected, Err.
	FormatError = core.FormatError
	// LimitError matches ErrLimit. Fields: Format, Entry, Limit (the field
	// name), Max, Value.
	LimitError = core.LimitError
)

// Limits bounds what input may make a reader do. A reader of this package
// applies MaxTotalSize (default 1 GiB, counted over everything read since
// NewReader or Reset, or by one Decompress; each meta-block is refused from its
// declared length, before any of it is produced), MaxWindowSize (default
// DefaultMaxWindowSize, the largest the format has) and, only if it is set,
// MaxExpansionRatio: Brotli itself expands without a useful bound. In every
// field zero means the default and a negative value, such as Unlimited, means no
// limit.
//
// Its fields, int64 unless noted: MaxEntries, MaxEntrySize, MaxTotalSize,
// MaxExpansionRatio, MaxNameLength (int), MaxNameDepth (int), MaxWindowSize
// and MaxMemory.
type Limits = core.Limits

// Unlimited, as the value of a limit, switches it off.
const Unlimited = core.Unlimited

// DefaultMaxWindowSize is the largest window a stream may declare unless
// Limits.MaxWindowSize says otherwise: that of 24 window bits, which is also the
// largest the format allows.
const DefaultMaxWindowSize = 1<<maxWindowBits - 16
