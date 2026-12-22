package brotli

import "math/bits"

const (
	maxCodeLength = 15
	rootBits      = 8
	rootMask      = 1<<rootBits - 1
	// maxAlphabet is the insert-and-copy alphabet, the largest there is.
	maxAlphabet = 704
)

// A decoding table is indexed by the next rootBits bits of input. An entry holds
// a symbol in its high half and in its low byte the bits the code takes. A
// count above rootBits means the high half is the offset, from the start of the
// table, of a second table indexed by the following count-rootBits bits.

// appendTable appends to arena the decoding table of the canonical code with
// these code lengths, 0 meaning a symbol is unused. The lengths must fill the
// code space exactly, or name exactly one symbol, which then takes no bits.
func appendTable(arena []uint32, lengths []uint8) []uint32 {
	var count, next [maxCodeLength + 1]int
	for _, l := range lengths {
		count[l&maxCodeLength]++
	}
	used := len(lengths) - count[0]
	base := len(arena)
	arena = append(arena, make([]uint32, 1<<rootBits)...)
	root := arena[base : base+1<<rootBits]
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
	var sorted [maxAlphabet]uint16
	for l, n := 1, 0; l <= maxCodeLength; l++ {
		next[l] = n
		n += count[l]
	}
	for s, l := range lengths {
		if l != 0 {
			sorted[next[l&maxCodeLength]] = uint16(s)
			next[l&maxCodeLength]++
		}
	}
	// Codes are read most significant bit first from a stream that is least
	// significant first, so the tables are indexed by reversed codes.
	code, i, length := 0, 0, 1
	for ; length <= rootBits; length++ {
		for n := count[length]; n > 0; n-- {
			e := uint32(sorted[i])<<16 | uint32(length)
			for k := int(bits.Reverse16(uint16(code)) >> (16 - length)); k < 1<<rootBits; k += 1 << length {
				root[k] = e
			}
			code++
			i++
		}
		code <<= 1
	}
	// Longer codes. Those that share their first rootBits bits are adjacent,
	// and the last of them is the longest.
	var longest [1 << rootBits]uint8
	for c, l := code, length; l <= maxCodeLength; l++ {
		for n := count[l]; n > 0; n-- {
			longest[c>>(l-rootBits)&rootMask] = uint8(l)
			c++
		}
		c <<= 1
	}
	for ; length <= maxCodeLength; length++ {
		for n := count[length]; n > 0; n-- {
			rev := int(bits.Reverse16(uint16(code)) >> (16 - length))
			low := rev & rootMask
			size := 1 << (int(longest[code>>(length-rootBits)&rootMask]) - rootBits)
			if arena[base+low]&0xff == 0 {
				offset := len(arena) - base
				arena = append(arena, make([]uint32, size)...)
				arena[base+low] = uint32(offset)<<16 | uint32(rootBits+bits.Len(uint(size))-1)
			}
			sub := arena[base+int(arena[base+low]>>16):][:size]
			e := uint32(sorted[i])<<16 | uint32(length)
			for k := rev >> rootBits; k < size; k += 1 << (length - rootBits) {
				sub[k] = e
			}
			code++
			i++
		}
		code <<= 1
	}
	return arena
}
