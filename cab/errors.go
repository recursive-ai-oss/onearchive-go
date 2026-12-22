package cab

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
)

// Limits bounds what input may make a reader do. In every field zero means the
// default and a negative value, such as Unlimited, means no limit.
//
//   - MaxEntries: files in the cabinet. Default 100,000.
//   - MaxEntrySize: size of one file. Default: only MaxTotalSize.
//   - MaxTotalSize: size of all files together. Default 1 GiB.
//   - MaxExpansionRatio: output of a folder per byte of its data blocks, judged
//     once a pass over the folder has produced 32 MiB. Default 1000.
//   - MaxNameLength: stored bytes in a name. Default 4096.
//   - MaxNameDepth: path components in a name. Default 64.
//   - MaxWindowSize and MaxMemory: the window of an LZX folder, at most 2 MiB.
//     Default 8 MiB.
//
// The entry count, names and sizes are checked when the cabinet is opened, the
// others while a file is read.
type Limits = core.Limits

// Unlimited, as the value of a limit, switches it off.
const Unlimited = core.Unlimited

// DefaultMaxWindowSize is the MaxWindowSize that zero stands for.
const DefaultMaxWindowSize = 8 << 20

const formatName = "cab"
