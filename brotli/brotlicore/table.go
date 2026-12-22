package brotlicore

import (
	"errors"

	"recursiveai.org/go/onearchive/internal/brotlibits"
)

// Limits of the prefix codes of RFC 7932.
const (
	MaxCodeLength = brotlibits.MaxCodeLength // the longest code
	MaxAlphabet   = brotlibits.MaxAlphabet   // the insert-and-copy alphabet, the largest
)

// Table decodes a prefix code. The zero value holds none. Building it again
// reuses its memory.
type Table struct{ entries []uint32 }

// measure returns the number of symbols that have a code and the part of the
// code space their lengths take, out of 1<<MaxCodeLength.
func measure(lengths []uint8) (used, space int, err error) {
	for _, l := range lengths {
		if l > MaxCodeLength {
			return 0, 0, invalid("code lengths of at most 15")
		}
		if l > 0 {
			used++
			space += 1 << (MaxCodeLength - l)
		}
	}
	return used, space, nil
}

// Build makes the table of the canonical code (RFC 7932 3.2) in which symbol i
// has lengths[i] bits, 0 meaning no code. It returns an error matching
// ErrFormat, and leaves the table holding no code, for more than MaxAlphabet
// lengths, a length above MaxCodeLength, or a code that is over-subscribed or
// incomplete. A code of one symbol, which takes no bits, is made with
// BuildSingle.
func (t *Table) Build(lengths []uint8) error {
	t.entries = t.entries[:0]
	if len(lengths) > MaxAlphabet {
		return invalid("an alphabet of at most 704 symbols")
	}
	_, space, err := measure(lengths)
	if err != nil {
		return err
	}
	if space != 1<<MaxCodeLength {
		return invalid("a complete prefix code")
	}
	t.entries = brotlibits.AppendTable(t.entries, lengths)
	return nil
}

// BuildSingle makes the table of the code of one symbol, which is decoded
// without reading any bits (RFC 7932 3.4). alphabet is from 1 to MaxAlphabet
// and symbol below it; otherwise it returns an error and leaves the table
// holding no code.
func (t *Table) BuildSingle(symbol, alphabet int) error {
	t.entries = t.entries[:0]
	if alphabet < 1 || alphabet > MaxAlphabet || symbol < 0 || symbol >= alphabet {
		return errors.New("brotlicore: an alphabet of 1 to 704 symbols and a symbol of it")
	}
	var lengths [MaxAlphabet]uint8
	lengths[symbol] = 1
	t.entries = brotlibits.AppendTable(t.entries, lengths[:alphabet])
	return nil
}

// Lookup decodes the symbol at the front of next, whose least significant bit
// is the first of the stream, and returns it with the number of bits its code
// takes, at most MaxCodeLength; the caller checks that so many were really
// there. A table that holds no code gives the symbol -1.
func (t *Table) Lookup(next uint32) (symbol, n int) {
	if len(t.entries) == 0 {
		return -1, 0
	}
	return brotlibits.Lookup(t.entries, uint64(next))
}
