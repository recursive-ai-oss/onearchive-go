package cpio

import (
	"errors"

	"recursiveai.org/go/onearchive/internal/core"
)

// Errors shared by all onearchive packages; match them with errors.Is.
var (
	// ErrFormat: the data is not valid for its format, or is truncated.
	ErrFormat = core.ErrFormat
	// ErrChecksum: content of a crc archive does not have its stored sum.
	ErrChecksum = core.ErrChecksum
	// ErrLimit: the input needs more than a configured limit allows.
	ErrLimit = core.ErrLimit
	// ErrUnsupported: a feature that is not implemented, or that cpio or a
	// streaming writer cannot provide.
	ErrUnsupported = core.ErrUnsupported
)

// Errors of a Writer.
var (
	// ErrHeader: a Header cannot be written, for example because a value does
	// not fit its field. The Writer can still be used.
	ErrHeader = errors.New("cpio: header cannot be written")
	// ErrWriteTooLong: more content was written than the entry's Size.
	ErrWriteTooLong = errors.New("cpio: write beyond the size of the entry")
)

// The typed errors behind the sentinels; get their details with errors.As.
type (
	// FormatError matches ErrFormat, and io.ErrUnexpectedEOF for truncated
	// data. Fields: Format, Entry, Offset (-1 if unknown), Expected, Err.
	FormatError = core.FormatError
	// ChecksumError matches ErrChecksum. Fields: Format, Entry, Offset,
	// Checksum.
	ChecksumError = core.ChecksumError
	// LimitError matches ErrLimit. Fields: Format, Entry, Limit (the field
	// name), Max, Value.
	LimitError = core.LimitError
	// UnsupportedError matches ErrUnsupported and errors.ErrUnsupported.
	// Fields: Format, Entry, Feature.
	UnsupportedError = core.UnsupportedError
)

// Limits bounds what input may make a reader do. In every field zero means the
// default and a negative value, such as Unlimited, means no limit.
// Zero is never a bound itself: the smallest limit is 1.
//
//   - MaxEntries: entries in an archive, the trailer not counted. Default
//     100,000.
//   - MaxEntrySize: content size of one entry. Default: only MaxTotalSize.
//   - MaxTotalSize: content size of all entries together, a hard-linked
//     content counted for every name that is given it. Default 1 GiB.
//   - MaxNameLength: stored bytes in an entry name or link target. Default 4096.
//   - MaxNameDepth: path components in an entry name. Default 64.
//
// The other fields do not apply to cpio, which does not compress.
type Limits = core.Limits

// Unlimited, as the value of a limit, switches it off.
const Unlimited = core.Unlimited

const formatName = "cpio"
