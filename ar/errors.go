package ar

import (
	"errors"

	"recursiveai.org/go/onearchive/internal/core"
)

// Errors shared by all onearchive packages; match them with errors.Is.
var (
	// ErrFormat: the data is not valid for its format, or is truncated.
	ErrFormat = core.ErrFormat
	// ErrLimit: the input needs more than a configured limit allows.
	ErrLimit = core.ErrLimit
	// ErrUnsupported: a feature that is not implemented, or that ar cannot
	// provide.
	ErrUnsupported = core.ErrUnsupported
)

// Errors of a Writer.
var (
	// ErrHeader: a Header or option cannot be written, for example because a
	// value does not fit its field. A Writer that refused a Header can still be
	// used.
	ErrHeader = errors.New("ar: header cannot be written")
	// ErrWriteTooLong: more content was written than the entry's Size.
	ErrWriteTooLong = errors.New("ar: write beyond the size of the entry")
)

// The typed errors behind the sentinels; get their details with errors.As.
type (
	// FormatError matches ErrFormat, and io.ErrUnexpectedEOF for truncated
	// data. Fields: Format, Entry, Offset (-1 if unknown), Expected, Err.
	FormatError = core.FormatError
	// LimitError matches ErrLimit. Fields: Format, Entry, Limit (the field or
	// option name), Max, Value.
	LimitError = core.LimitError
	// UnsupportedError matches ErrUnsupported and errors.ErrUnsupported.
	// Fields: Format, Entry, Feature.
	UnsupportedError = core.UnsupportedError
)

// Limits bounds what input may make a reader do. In every field zero means the
// default and a negative value, such as Unlimited, means no limit.
// Zero is never a bound itself: the smallest limit is 1.
//
//   - MaxEntries: members in an archive, symbol and name tables included
//     whether or not they are listed. Default 100,000.
//   - MaxEntrySize: content size of one listed member. Default: only
//     MaxTotalSize.
//   - MaxTotalSize: content size of all listed members together. Default 1 GiB.
//   - MaxNameLength: stored bytes in a name. Default 4096.
//   - MaxNameDepth: path components in a name. Default 64.
//
// The other fields do not apply to ar, which does not compress. The long-name
// table has its own bound, WithMaxNameTableSize.
type Limits = core.Limits

// Unlimited, as the value of a limit, switches it off.
const Unlimited = core.Unlimited

const formatName = "ar"
