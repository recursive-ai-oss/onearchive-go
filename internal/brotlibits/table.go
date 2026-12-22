package brotlibits

import "math/bits"

// Limits of the prefix codes of RFC 7932.
const (
	MaxCodeLength = 15
	// MaxAlphabet is the insert-and-copy alphabet, the largest there is.
	MaxAlphabet = 704
	// RootBits index the first level of a decoding table.
	RootBits = 8
	rootMask = 1<<RootBits - 1
)

// A decoding table is indexed by the next RootBits bits of input. An entry holds
// a symbol in its high half and in its low byte the bits the code takes. A
// count above RootBits means the high half is the offset, from the start of the
// table, of a second table indexed by the following count-RootBits bits.

// Lookup returns the symbol at the front of next in a table of AppendTable, and
// the bits its code takes.
func Lookup(table []uint32, next uint64) (symbol, n int) {
	e := table[next&rootMask]
	k := uint(e & 0xff)
	if k > RootBits {
		e = table[int(e>>16)+int(next>>RootBits)&(1<<(k-RootBits)-1)]
		k = uint(e & 0xff)
	}
	return int(e >> 16), int(k)
}

// AppendTable appends to arena the decoding table of the canonical code with
// these code lengths, 0 meaning a symbol is unused. The lengths must fill the
// code space exactly, or name exactly one symbol, which then takes no bits.
func AppendTable(arena []uint32, lengths []uint8) []uint32 {
	var count, next [MaxCodeLength + 1]int
	for _, l := range lengths {
		count[l&MaxCodeLength]++
	}
	used := len(lengths) - count[0]
	base := len(arena)
	arena = append(arena, make([]uint32, 1<<RootBits)...)
	root := arena[base : base+1<<RootBits]
	if used == 1 {
		for s, l := range lengths {
			if l != 0 {
				for i := range root {
					root[i] = uint32(s) << 16
				}
			}
		}
		return arena
	}
	// The symbols sorted by code length, then value.
	var sorted [MaxAlphabet]uint16
	for l, n := 1, 0; l <= MaxCodeLength; l++ {
		next[l] = n
		n += count[l]
	}
	for s, l := range lengths {
		if l != 0 {
			sorted[next[l&MaxCodeLength]] = uint16(s)
			next[l&MaxCodeLength]++
		}
	}
	// Codes are read most significant bit first from a stream that is least
	// significant first, so the tables are indexed by reversed codes.
	code, i, length := 0, 0, 1
	for ; length <= RootBits; length++ {
		for n := count[length]; n > 0; n-- {
			e := uint32(sorted[i])<<16 | uint32(length)
			for k := int(bits.Reverse16(uint16(code)) >> (16 - length)); k < 1<<RootBits; k += 1 << length {
				root[k] = e
			}
			code++
			i++
		}
		code <<= 1
	}
	// Longer codes. Those that share their first RootBits bits are adjacent,
	// and the last of them is the longest.
	var longest [1 << RootBits]uint8
	for c, l := code, length; l <= MaxCodeLength; l++ {
		for n := count[l]; n > 0; n-- {
			longest[c>>(l-RootBits)&rootMask] = uint8(l)
			c++
		}
		c <<= 1
	}
	for ; length <= MaxCodeLength; length++ {
		for n := count[length]; n > 0; n-- {
			rev := int(bits.Reverse16(uint16(code)) >> (16 - length))
			low := rev & rootMask
			size := 1 << (int(longest[code>>(length-RootBits)&rootMask]) - RootBits)
			if arena[base+low]&0xff == 0 {
				offset := len(arena) - base
				arena = append(arena, make([]uint32, size)...)
				arena[base+low] = uint32(offset)<<16 | uint32(RootBits+bits.Len(uint(size))-1)
			}
			sub := arena[base+int(arena[base+low]>>16):][:size]
			e := uint32(sorted[i])<<16 | uint32(length)
			for k := rev >> RootBits; k < size; k += 1 << (length - RootBits) {
				sub[k] = e
			}
			code++
			i++
		}
		code <<= 1
	}
	return arena
}
