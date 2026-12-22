package iso9660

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
	// ErrUnsupported: a feature that is not implemented, or that the image
	// being written cannot hold.
	ErrUnsupported = core.ErrUnsupported
)

// Errors of a Writer.
var (
	// ErrHeader: a Header or option cannot be written, for example because a
	// name is already taken. A Writer that refused a Header can still be used.
	ErrHeader = errors.New("iso9660: header cannot be written")
	// ErrWriteTooLong: more content was written than the entry's Size.
	ErrWriteTooLong = errors.New("iso9660: write beyond the size of the entry")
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
//   - MaxEntries: files and directories in an image, the root not counted.
//     Default 100,000.
//   - MaxEntrySize: content size of one file. Default: only MaxTotalSize.
//   - MaxTotalSize: content size of all files together, content that several
//     names share counted for each. Default 1 GiB.
//   - MaxNameLength: bytes in an entry's path or link target. Default 4096.
//   - MaxNameDepth: components in an entry's path. Default 64.
//
// The other fields do not apply to ISO 9660, which does not compress. What the
// format itself needs bounded has reader options.
type Limits = core.Limits

// Unlimited, as the value of a limit, switches it off.
const Unlimited = core.Unlimited

const formatName = "iso9660"
