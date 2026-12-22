package brotlicore

import (
	"errors"

	"recursiveai.org/go/onearchive/internal/brotlibits"
)

// LengthBuilder chooses Huffman code lengths. The zero value is ready; keeping
// one saves allocating its working memory.
type LengthBuilder struct{ h brotlibits.Builder }

// Build sets lengths[i] to the code length of a symbol that occurs freq[i]
// times, none longer than maxBits, and to 0 for a symbol that does not occur.
// The code is the cheapest within that limit and complete, except that a symbol occurring alone gets length 1: see
// [BitWriter.WriteCode], which writes it as a code of no bits.
//
// lengths and freq must be equally long, at most MaxAlphabet; maxBits from 1 to
// MaxCodeLength, and large enough for the symbols that occur. Otherwise Build
// returns an error and leaves lengths alone.
func (b *LengthBuilder) Build(lengths []uint8, freq []uint32, maxBits int) error {
	if len(lengths) != len(freq) || len(freq) > MaxAlphabet {
		return errors.New("brotlicore: lengths and frequencies must be equally long, at most 704")
	}
	if maxBits < 1 || maxBits > MaxCodeLength {
		return errors.New("brotlicore: a length limit must be from 1 to 15")
	}
	used := 0
	for _, f := range freq {
		if f != 0 {
			used++
		}
	}
	if used > 1<<maxBits {
		return errors.New("brotlicore: more symbols than codes of that length")
	}
	b.h.Optimal(freq, lengths, maxBits)
	return nil
}

// CanonicalCodes sets codes[i] to the code of symbol i in the canonical code of
// these lengths (RFC 7932 3.2), with its bits reversed so that
// [BitWriter.WriteBits] sends it as the format wants and [Table.Lookup] reads
// it: its least significant bit goes first. The entry of a symbol without a
// code is 0.
//
// The two slices must be equally long, at most MaxAlphabet, and the lengths at
// most MaxCodeLength and not over-subscribed; otherwise it returns an error
// matching ErrFormat.
func CanonicalCodes(codes []uint16, lengths []uint8) error {
	if len(codes) != len(lengths) || len(lengths) > MaxAlphabet {
		return invalid("equally long codes and lengths, at most 704")
	}
	_, space, err := measure(lengths)
	if err != nil {
		return err
	}
	if space > 1<<MaxCodeLength {
		return invalid("a code that is not over-subscribed")
	}
	clear(codes)
	brotlibits.CanonicalCodes(lengths, codes)
	return nil
}
