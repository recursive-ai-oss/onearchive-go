package onearchive

import "recursiveai.org/go/onearchive/internal/core"

// Errors shared by all onearchive packages; match them with errors.Is.
var (
	// ErrFormat: the data is not valid for its format, or is truncated.
	ErrFormat = core.ErrFormat
	// ErrChecksum: content does not match its checksum or authentication code.
	ErrChecksum = core.ErrChecksum
	// ErrLimit: the input needs more than a configured limit allows.
	ErrLimit = core.ErrLimit
	// ErrPassword: encrypted data was opened without the right password.
	ErrPassword = core.ErrPassword
	// ErrUnsupported: the data uses a feature that is not implemented.
	ErrUnsupported = core.ErrUnsupported
	// ErrUnsafePath: extraction refused to write an entry.
	ErrUnsafePath = core.ErrUnsafePath
	// ErrDictionary: the dictionary the data needs is missing or is another one.
	ErrDictionary = core.ErrDictionary
	// ErrHeader is matched by every error of a call that a Writer refused and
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
	// ChecksumError matches ErrChecksum. Fields: Format, Entry, Offset (-1 if
	// unknown), Checksum.
	ChecksumError = core.ChecksumError
	// LimitError matches ErrLimit. Fields: Format, Entry, Limit (the field or
	// option name), Max, Value.
	LimitError = core.LimitError
	// PasswordError matches ErrPassword. Fields: Format, Entry, Wrong (false
	// if no password was given).
	PasswordError = core.PasswordError
	// UnsupportedError matches ErrUnsupported and errors.ErrUnsupported.
	// Fields: Format, Entry, Feature.
	UnsupportedError = core.UnsupportedError
	// UnsafePathError matches ErrUnsafePath. Fields: Format, Entry, Rule.
	// With the rule "existing-file" it matches fs.ErrExist too.
	UnsafePathError = core.UnsafePathError
	// DictionaryError matches ErrDictionary. Fields: Format, Entry, ID.
	DictionaryError = core.DictionaryError
)

// Limits bounds what input may make a reader do. In every field zero means the
// default and a negative value, such as Unlimited, means no limit.
// Zero is never a bound itself: the smallest limit is 1.
//
//   - MaxEntries: entries in an archive, and, apart from them, the directories
//     an extraction makes only because the path of an entry needs them.
//     Default 100,000.
//   - MaxEntrySize: expanded size of one entry. Default: only MaxTotalSize.
//   - MaxTotalSize: expanded size of all entries together. Default 1 GiB.
//   - MaxExpansionRatio: output bytes per compressed byte, judged once output
//     passes 32 MiB. Default 1000.
//   - MaxNameLength: bytes in an entry name or link target. Default 4096.
//   - MaxNameDepth: path components in an entry name. Default 64.
//   - MaxWindowSize: window or dictionary a decoder allocates. The default is
//     the format's: 128 MiB for Zstandard, xz, lzip, LZMA and 7z, 8 MiB for
//     LZ4.
//   - MaxMemory: model memory a decoder allocates. Default depends on the format.
type Limits = core.Limits

// Unlimited, as the value of a limit, switches it off.
const Unlimited = core.Unlimited
