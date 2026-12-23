package rar

import "recursiveai.org/go/onearchive/internal/core"

// Errors shared by all onearchive packages; match them with errors.Is.
var (
	// ErrFormat: the data is not valid for its format, or is truncated.
	ErrFormat = core.ErrFormat
	// ErrChecksum: content does not match its checksum or authentication code.
	ErrChecksum = core.ErrChecksum
	// ErrLimit: the input needs more than a configured limit allows.
	ErrLimit = core.ErrLimit
	// ErrUnsupported: the data uses a feature that is not implemented.
	ErrUnsupported = core.ErrUnsupported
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
	// UnsupportedError matches ErrUnsupported and errors.ErrUnsupported.
	// Fields: Format, Entry, Feature.
	UnsupportedError = core.UnsupportedError
)

// Limits bounds what input may make a reader do. In every field zero means the
// default and a negative value, such as Unlimited, means no limit.
//
//   - MaxEntries: entries in an archive. Default 100,000.
//   - MaxEntrySize: size of one entry. Default: only MaxTotalSize.
//   - MaxTotalSize: size of all entries together. Default 1 GiB.
//   - MaxNameLength: bytes in a name or link target. Default 4096.
//   - MaxNameDepth: path components in a name. Default 64.
//
// They are checked when an entry's header is read, before the entry is
// returned. The other fields do not apply: nothing is decompressed.
type Limits = core.Limits

// Unlimited, as the value of a limit, switches it off.
const Unlimited = core.Unlimited

const formatName = "rar"

// UnsupportedKind says what about an archive cannot be read.
type UnsupportedKind uint8

// The kinds of unsupported data.
const (
	CompressedEntry  UnsupportedKind = iota + 1 // method 1 to 5
	EncryptedEntry                              // the entry's data is encrypted
	EncryptedHeaders                            // the archive's headers are encrypted
	RAR4Archive                                 // the older archive format
)

// KindError is the error for data this package does not read. It wraps an
// *UnsupportedError, so it matches ErrUnsupported.
type KindError struct {
	Kind UnsupportedKind
	// Method and DictionarySize are those of the entry, for CompressedEntry.
	Method         int
	DictionarySize int64
	Err            *UnsupportedError
}

// Error implements error.
func (e *KindError) Error() string { return e.Err.Error() }

// Unwrap returns the *UnsupportedError.
func (e *KindError) Unwrap() error { return e.Err }

func unsupported(kind UnsupportedKind, entry, feature string) *KindError {
	return &KindError{Kind: kind, Err: &UnsupportedError{Format: formatName, Entry: entry, Feature: feature}}
}

// String returns the name of the value: "compressed entry", "encrypted entry", "encrypted headers" or "RAR 4 archive",
// or "unknown" for a value that is none of the constants.
func (k UnsupportedKind) String() string {
	names := [...]string{"compressed entry", "encrypted entry", "encrypted headers", "RAR 4 archive"}
	if k >= 1 && int(k)-1 < len(names) {
		return names[k-1]
	}
	return "unknown"
}
