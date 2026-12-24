package tar

import (
	"recursiveai.org/go/onearchive/internal/core"
)

// Errors shared by all onearchive packages; match them with errors.Is.
var (
	// ErrFormat: the data is not valid for its format, or is truncated.
	ErrFormat = core.ErrFormat
	// ErrLimit: the input needs more than a configured limit allows.
	ErrLimit = core.ErrLimit
	// ErrUnsupported: the data uses a feature that is not implemented.
	ErrUnsupported = core.ErrUnsupported
)

// Errors of a Writer.
var (
	// ErrHeader is matched by every error of a call that the Writer refused and
	// that leaves it usable: a header the format cannot hold, for one.
	ErrHeader = core.ErrHeader
	// ErrWriteTooLong: more content was written than the declared size.
	ErrWriteTooLong = core.ErrWriteTooLong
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
//   - MaxEntries: entries in an archive. Default 100,000.
//   - MaxEntrySize: content size of one entry, holes of a sparse file
//     included. Default: only MaxTotalSize.
//   - MaxTotalSize: content size of all entries together. It bounds as well,
//     separately, what headers hold beyond that: of each entry's extended
//     headers and sparse map blocks, the first 2048 bytes are free and every
//     byte beyond counts 4 times. Default 1 GiB.
//   - MaxNameLength: stored bytes in an entry name or link target. Default 4096.
//   - MaxNameDepth: path components in an entry name. Default 64.
//
// The other fields do not apply to tar, which does not compress; the expansion
// of sparse files is bounded by MaxTotalSize.
type Limits = core.Limits

// Unlimited, as the value of a limit, switches it off.
const Unlimited = core.Unlimited

const formatName = "tar"
