package bzip2core

import "errors"

// Codes are canonical: those of one length are consecutive in symbol order,
// and follow on from those one bit shorter.

// checkLengths reports whether lengths are a code a block can declare.
func checkLengths(lengths []uint8) error {
	if len(lengths) < 3 || len(lengths) > MaxSymbols {
		return errors.New("bzip2core: a code of 3 to 258 symbols")
	}
	space := 0
	for _, l := range lengths {
		if l < 1 || l > MaxCodeLength {
			return invalid("code lengths from 1 to 20")
		}
		space += 1 << (MaxCodeLength - l)
	}
	if space > 1<<MaxCodeLength {
		return invalid("code lengths that fit a prefix code")
	}
	return nil
}

// CanonicalCodes sets codes[i] to the code of symbol i, in its low lengths[i]
// bits, ready for BlockWriter.WriteBits. The slices must be equally long, from
// 3 to MaxSymbols, and the lengths from 1 to MaxCodeLength and not
// over-subscribed; otherwise it returns an error and leaves codes alone.
func CanonicalCodes(codes []uint32, lengths []uint8) error {
	if len(codes) != len(lengths) {
		return errors.New("bzip2core: codes and lengths must be equally long")
	}
	if err := checkLengths(lengths); err != nil {
		return err
	}
	var packed [MaxSymbols]uint32
	canonical(&packed, lengths)
	for i := range codes {
		codes[i] = packed[i] >> 8
	}
	return nil
}

// canonical assigns the codes a reader derives from the lengths, as
// code<<8 | length.
func canonical(codes *[MaxSymbols]uint32, lengths []uint8) {
	var count, next [MaxCodeLength + 1]uint32
	for _, l := range lengths {
		count[l]++
	}
	var code uint32
	for l := 1; l <= MaxCodeLength; l++ {
		code = (code + count[l-1]) << 1
		next[l] = code
	}
	for s, l := range lengths {
		codes[s] = next[l]<<8 | uint32(l)
		next[l]++
	}
}

const fastBits = 10

// Table decodes one code. The zero Table decodes nothing.
type Table struct {
	// fast is indexed by the next fastBits bits: length<<9 | symbol, or 0 for
	// a longer code or none.
	fast   [1 << fastBits]uint16
	first  [MaxCodeLength + 1]uint32 // first code of each length
	count  [MaxCodeLength + 1]uint32 // codes of each length
	offset [MaxCodeLength + 1]uint32 // index in symbols of the first
	symbol [MaxSymbols]uint16        // symbols in code order
}

// Build makes the table of the code in which symbol i has lengths[i] bits.
// There must be 3 to MaxSymbols lengths, each from 1 to MaxCodeLength. A code
// that leaves some codes unassigned is accepted: meeting one is then the error.
// An over-subscribed code, or a bad length, is an error, and leaves the table
// decoding nothing.
func (t *Table) Build(lengths []uint8) error {
	if err := checkLengths(lengths); err != nil {
		*t = Table{}
		return err
	}
	t.count = [MaxCodeLength + 1]uint32{}
	for _, l := range lengths {
		t.count[l]++
	}
	var code, index uint32
	var next [MaxCodeLength + 1]uint32
	for l := 1; l <= MaxCodeLength; l++ {
		code = (code + t.count[l-1]) << 1
		t.first[l] = code
		t.offset[l] = index
		next[l] = index
		index += t.count[l]
	}
	for s, l := range lengths {
		t.symbol[next[l]] = uint16(s)
		next[l]++
	}
	clear(t.fast[:])
	for l := 1; l <= fastBits; l++ {
		for i := range t.count[l] {
			e := uint16(l)<<9 | t.symbol[t.offset[l]+i]
			from := (t.first[l] + i) << (fastBits - l)
			run := t.fast[from : from+1<<(fastBits-l)]
			for j := range run {
				run[j] = e
			}
		}
	}
	return nil
}

// Lookup decodes the code at the front of next, whose most significant bit is
// the first of the stream, and returns its symbol and length. It looks at no
// more than MaxCodeLength bits; the caller checks that length of them were
// really there. A length of 0 means that no code starts so.
func (t *Table) Lookup(next uint32) (symbol, length int) {
	e := t.fast[next>>(32-fastBits)]
	if e == 0 {
		e = t.long(next)
	}
	return int(e & 511), int(e >> 9)
}

// long finds a code of more than fastBits bits, as a fast entry. It stays a
// call, which lets Lookup be inlined.
//
//go:noinline
func (t *Table) long(next uint32) uint16 {
	for l := fastBits + 1; l <= MaxCodeLength; l++ {
		if d := next>>(32-l) - t.first[l]; d < t.count[l] {
			return uint16(l)<<9 | t.symbol[t.offset[l]+d]
		}
	}
	return 0
}
