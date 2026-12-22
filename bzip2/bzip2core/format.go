package bzip2core

import "recursiveai.org/go/onearchive/internal/core"

// The numbers of the format.
const (
	BlockMagic uint64 = 0x314159265359 // the 48 bits that start a block
	EndMagic   uint64 = 0x177245385090 // the 48 bits that end a stream

	BlockUnit    = 100000        // block size per level
	MaxBlockSize = 9 * BlockUnit // the most symbols a block holds after the sort

	GroupSize    = 50    // symbols coded with one table
	MaxTables    = 6     // code tables of one block
	MaxSymbols   = 258   // two run symbols, 255 move-to-front positions, end of block
	MaxSelectors = 18002 // the most a largest block can use
)

// The bounds of code lengths.
const (
	// MinCodeLength is the lowest limit on code lengths that every alphabet
	// fits.
	MinCodeLength = 9
	// MaxCodeLength is the longest code the format allows.
	MaxCodeLength = 20
	// DefaultMaxCodeLength is the longest code the bzip2 tool writes.
	DefaultMaxCodeLength = 17
)

// ErrFormat is matched by the errors for data that cannot be what it is given
// as. It is the same value as bzip2.ErrFormat.
var ErrFormat = core.ErrFormat

// FormatError is the typed error behind ErrFormat.
// Fields: Format, Entry, Offset (-1 if unknown), Expected, Err.
type FormatError = core.FormatError

func invalid(expected string) error {
	return &FormatError{Format: "bzip2", Offset: -1, Expected: expected}
}
