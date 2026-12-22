package cfb

import (
	"recursiveai.org/go/onearchive/internal/core"
)

// Errors shared by all onearchive packages; match them with errors.Is.
var (
	// ErrFormat: the data is not valid for its format, or is truncated.
	ErrFormat = core.ErrFormat
	// ErrLimit: the input, or what a Writer is given, needs more than a
	// configured limit allows.
	ErrLimit = core.ErrLimit
	// ErrUnsupported: the format cannot hold what a Writer was given.
	ErrUnsupported = core.ErrUnsupported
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
// default and a negative value, such as Unlimited, means no limit. Zero is
// never a bound itself: the smallest limit is 1. A Reader applies
// these fields, all of them while it is being made:
//
//   - MaxEntries: storages and streams of the tree, the root not counted.
//     Default 100,000.
//   - MaxEntrySize: size of one stream. Default: only MaxTotalSize.
//   - MaxTotalSize: size of all streams together. Default 1 GiB.
//   - MaxNameLength: bytes in an entry's path, the SafeName of each component
//     joined by '/', as Entry.All yields it. Default 4096.
//   - MaxNameDepth: storages and streams on an entry's path; a stream directly
//     under the root has depth 1. Default 64.
//
// Nothing is decompressed, so MaxExpansionRatio, MaxWindowSize and MaxMemory do
// not apply: what a Reader holds is proportional to the file.
type Limits = core.Limits

// Unlimited, as the value of a limit, switches it off.
const Unlimited = core.Unlimited
