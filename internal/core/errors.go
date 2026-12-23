// Package core holds what every onearchive package shares: the errors, the
// limits and bounded access to input. Public packages re-export the errors and
// Limits, so that a value matched in one package matches in all of them.
package core

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"strconv"
)

// The sentinels every typed error below matches with errors.Is.
var (
	ErrFormat      = errors.New("onearchive: invalid data")
	ErrChecksum    = errors.New("onearchive: checksum mismatch")
	ErrLimit       = errors.New("onearchive: limit exceeded")
	ErrPassword    = errors.New("onearchive: password missing or wrong")
	ErrUnsupported = errors.New("onearchive: unsupported feature")
	ErrUnsafePath  = errors.New("onearchive: unsafe path")
	ErrDictionary  = errors.New("onearchive: dictionary missing or wrong")
	// ErrHeader is matched by every error of a Writer that refused what it was
	// asked and is still usable.
	ErrHeader       = errors.New("onearchive: header cannot be written")
	ErrWriteTooLong = errors.New("onearchive: write beyond the declared size")
)

// Refused makes err, met by a Writer that stays usable, match ErrHeader as
// well as whatever it matched before. A nil err and a context's are left alone.
func Refused(err error) error {
	if err == nil || errors.Is(err, ErrHeader) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return refusal{err}
}

// HeaderError reports a header that a format cannot hold. It matches ErrHeader.
// format starts the message; detail and args are as for fmt.Errorf.
func HeaderError(format, detail string, args ...any) error {
	return refusal{fmt.Errorf(format+": header cannot be written: "+detail, args...)}
}

type refusal struct{ error }

func (r refusal) Is(target error) bool { return target == ErrHeader }

func (r refusal) Unwrap() error { return r.error }

// FormatError reports data that is not valid for its format. It matches
// ErrFormat. For input that ends early Err is io.ErrUnexpectedEOF, so the error
// matches that too.
type FormatError struct {
	Format   string // "zip", "deflate", ...
	Entry    string // entry name; empty if none
	Offset   int64  // byte offset in the input; -1 if unknown
	Expected string // what the format requires there; completes "expected ..."
	Err      error  // underlying cause; may be nil
}

// Error implements error.
func (e *FormatError) Error() string {
	s := prefix(e.Format, e.Entry)
	if errors.Is(e.Err, io.ErrUnexpectedEOF) {
		s += "truncated data"
	} else {
		s += "invalid data"
	}
	if e.Offset >= 0 {
		s += " at byte offset " + strconv.FormatInt(e.Offset, 10)
	}
	if e.Expected != "" {
		s += ": expected " + e.Expected
	}
	if e.Err != nil && e.Err != io.ErrUnexpectedEOF {
		s += ": " + e.Err.Error()
	}
	return s
}

// Is reports whether target is ErrFormat.
func (e *FormatError) Is(target error) bool { return target == ErrFormat }

// Unwrap returns the underlying cause.
func (e *FormatError) Unwrap() error { return e.Err }

// ChecksumError reports content that does not match its stored checksum or
// authentication code. It matches ErrChecksum, not ErrFormat.
type ChecksumError struct {
	Format   string
	Entry    string // entry name; empty if none
	Offset   int64  // byte offset in the input; -1 if unknown
	Checksum string // "CRC-32", "Adler-32", ...
}

// Error implements error.
func (e *ChecksumError) Error() string {
	s := prefix(e.Format, e.Entry) + e.Checksum + " mismatch"
	if e.Offset >= 0 {
		s += " at byte offset " + strconv.FormatInt(e.Offset, 10)
	}
	return s
}

// Is reports whether target is ErrChecksum.
func (e *ChecksumError) Is(target error) bool { return target == ErrChecksum }

// LimitError reports input that needs more than a configured limit allows. It
// matches ErrLimit.
type LimitError struct {
	Format string
	Entry  string // entry name; empty if none
	Limit  string // name of the Limits field or option, such as "MaxTotalSize"
	Max    int64  // the configured limit
	Value  int64  // what the input asked for, or had reached; math.MaxInt64 if larger
}

// Error implements error.
func (e *LimitError) Error() string {
	return prefix(e.Format, e.Entry) + e.Limit + " exceeded: " + strconv.FormatInt(e.Value, 10) +
		" is over the limit of " + strconv.FormatInt(e.Max, 10)
}

// Is reports whether target is ErrLimit.
func (e *LimitError) Is(target error) bool { return target == ErrLimit }

// PasswordError reports encrypted data opened without the right password. It
// matches ErrPassword.
type PasswordError struct {
	Format string
	Entry  string // entry name; empty if none
	Wrong  bool   // false: no password was given; true: it was rejected
}

// Error implements error.
func (e *PasswordError) Error() string {
	if e.Wrong {
		return prefix(e.Format, e.Entry) + "wrong password"
	}
	return prefix(e.Format, e.Entry) + "password required"
}

// Is reports whether target is ErrPassword.
func (e *PasswordError) Is(target error) bool { return target == ErrPassword }

// UnsupportedError reports valid data that uses a feature this library does not
// implement. It matches ErrUnsupported and errors.ErrUnsupported.
type UnsupportedError struct {
	Format  string
	Entry   string // entry name; empty if none
	Feature string // "compression method 6", "spanned archives", ...
}

// Error implements error.
func (e *UnsupportedError) Error() string {
	return prefix(e.Format, e.Entry) + "unsupported " + e.Feature
}

// Is reports whether target is ErrUnsupported or errors.ErrUnsupported.
func (e *UnsupportedError) Is(target error) bool {
	return target == ErrUnsupported || target == errors.ErrUnsupported
}

// UnsafePathError reports an entry that extraction refuses to write. It matches
// ErrUnsafePath.
type UnsafePathError struct {
	Format string
	Entry  string // entry name as stored
	Rule   string // the rule it broke, such as "path-traversal"
}

// Error implements error.
func (e *UnsafePathError) Error() string {
	return prefix(e.Format, e.Entry) + "unsafe entry (" + e.Rule + ")"
}

// Is reports whether target is ErrUnsafePath, or fs.ErrExist for the rule
// "existing-file".
func (e *UnsafePathError) Is(target error) bool {
	return target == ErrUnsafePath || target == fs.ErrExist && e.Rule == "existing-file"
}

// DictionaryError reports data that needs a dictionary which was not supplied,
// or is not the one supplied. It matches ErrDictionary.
type DictionaryError struct {
	Format string
	Entry  string // entry name; empty if none
	ID     uint32 // the dictionary the data names
}

// Error implements error.
func (e *DictionaryError) Error() string {
	return prefix(e.Format, e.Entry) + "missing or wrong dictionary " + strconv.FormatUint(uint64(e.ID), 10)
}

// Is reports whether target is ErrDictionary.
func (e *DictionaryError) Is(target error) bool { return target == ErrDictionary }

// prefix starts a message. Entry names are quoted: they come from the input.
func prefix(format, entry string) string {
	if format == "" {
		format = "onearchive"
	}
	if entry == "" {
		return format + ": "
	}
	return format + ": entry " + strconv.Quote(entry) + ": "
}

// Invalid makes err, which refuses a setting, match fs.ErrInvalid as well as
// whatever it matched before. A nil err is left alone.
func Invalid(err error) error {
	if err == nil || errors.Is(err, fs.ErrInvalid) {
		return err
	}
	return invalid{err}
}

type invalid struct{ error }

func (e invalid) Is(target error) bool { return target == fs.ErrInvalid }

func (e invalid) Unwrap() error { return e.error }
