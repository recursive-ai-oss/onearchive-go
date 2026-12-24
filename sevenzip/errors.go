package sevenzip

import (
	"errors"

	"recursiveai.org/go/onearchive/internal/core"
)

const formatName = "7z"

// Errors shared by all onearchive packages; match them with errors.Is.
var (
	// ErrFormat: the data is not valid for its format, or is truncated.
	ErrFormat = core.ErrFormat
	// ErrChecksum: content does not match its checksum.
	ErrChecksum = core.ErrChecksum
	// ErrLimit: the input needs more than a configured limit allows.
	ErrLimit = core.ErrLimit
	// ErrPassword: encrypted data was opened without the right password.
	ErrPassword = core.ErrPassword
	// ErrUnsupported: the data or the request uses a feature that is not
	// implemented.
	ErrUnsupported = core.ErrUnsupported
)

// Errors of the Writer.
var (
	// ErrHeader is matched by every error of a call that the Writer refused and
	// that leaves it usable: a header the format cannot hold, for one.
	ErrHeader = core.ErrHeader
	// ErrContentSize: an entry was given more or less content than its Size.
	ErrContentSize = errors.New("7z: content does not match the declared size")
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
	// PasswordError matches ErrPassword. Fields: Format, Entry (empty for an
	// encrypted header), Wrong (false if no password was given).
	PasswordError = core.PasswordError
	// UnsupportedError matches ErrUnsupported and errors.ErrUnsupported.
	// Fields: Format, Entry, Feature.
	UnsupportedError = core.UnsupportedError
)

// Limits bounds what input may make a reader do. In every field zero means the
// default and a negative value, such as Unlimited, means no limit.
// Zero is never a bound itself: the smallest limit is 1.
//
//   - MaxEntries: entries in an archive, and folders. Default 100,000.
//   - MaxEntrySize: expanded size of one entry. Default: only MaxTotalSize.
//   - MaxTotalSize: expanded size of all entries together, and of any one
//     coder's output. It bounds as well, separately, what coders in a chain
//     produce beyond the content: output that is
//     decompressed again counts 32 times what it has beyond its folder's packed
//     streams, output to a filter or cipher what it has beyond the content.
//     Default 1 GiB.
//   - MaxExpansionRatio: output bytes per packed byte of a folder, judged once
//     output passes 32 MiB. Default 1000.
//   - MaxNameLength: bytes in an entry name, and a quarter of the bytes in a
//     link target. Default 4096.
//   - MaxNameDepth: path components in an entry name. Default 64.
//   - MaxWindowSize: the dictionaries and windows of one folder's decoders
//     together. Default 128 MiB, as zstd.DefaultMaxWindowSize.
//   - MaxMemory: PPMd model memory of one folder's decoders together. Default
//     256 MiB.
type Limits = core.Limits

// Unlimited, as the value of a limit, switches it off.
const Unlimited = core.Unlimited

func formatError(off int64, entry, expected string) error {
	return &FormatError{Format: formatName, Entry: entry, Offset: off, Expected: expected}
}

func unsupported(entry, feature string) error {
	return &UnsupportedError{Format: formatName, Entry: entry, Feature: feature}
}
