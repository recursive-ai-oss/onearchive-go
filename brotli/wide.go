package brotli

import "recursiveai.org/go/onearchive/internal/brotlibits"

// The fast path reads command and distance codes with tables whose entries also
// say what the symbol stands for, so that one load has it all. A wide table is
// laid out as the narrow one it is made from, second levels included.
//
// An entry holds, from its low byte up: the bits of the code and of the extra
// bits after it together, and the bits of the code alone. A root entry whose
// code is longer than RootBits says so in the second, and has the offset of its
// second level in the high half.
//
// A command entry goes on with the insert extra bits, then the copy extra bits
// with commandImplicit, the insert length base and the copy length base, 16 bits
// each. A distance entry goes on with the number of extra bits, the flags below
// and, in the high half, the base of the distance.
const (
	commandImplicit = 1 << 31 // the distance is the last one

	distRecent = 1 << 24 // which of the last distances a short code starts from
	distShort  = 1 << 26 // the high half is a signed offset from it
	distKeep   = 1 << 27 // code 0: the last distances stay as they are
)

// widen appends the wide form of the table at off in the arena, the last one
// there, and returns where it starts.
func (d *decoder) widen(off int, entry func(d *decoder, sym, n int) uint64) int32 {
	narrow := d.arena[off:]
	base := len(d.wide)
	d.wide = append(d.wide, make([]uint64, len(narrow))...)
	wide := d.wide[base:]
	for i, e := range narrow {
		if n := e & 0xff; i < 1<<brotlibits.RootBits && n > brotlibits.RootBits {
			wide[i] = uint64(e>>16)<<32 | uint64(n)<<8
		} else {
			wide[i] = entry(d, int(e>>16), int(n))
		}
	}
	return int32(base)
}

func commandEntry(_ *decoder, sym, n int) uint64 {
	c := &commandTable[sym&1023]
	e := uint64(n+int(c.insertExtra)) | uint64(n)<<8 | uint64(c.insertExtra)<<16 |
		uint64(c.copyExtra)<<24 | uint64(c.insertBase)<<32 | uint64(c.copyBase)<<48
	if c.implicit {
		e |= commandImplicit
	}
	return e
}

// distanceEntry is the entry of distance code sym (RFC 7932 4).
func distanceEntry(d *decoder, code, n int) uint64 {
	var extra, base int
	var flags uint64
	switch {
	case code < 4:
		flags = distShort | uint64(code)*distRecent
	case code < 16:
		i, k := 0, code-4
		if k >= 6 {
			i, k = 1, k-6
		}
		base = 1 + k>>1
		if k&1 == 0 {
			base = -base
		}
		flags = distShort | uint64(i)*distRecent
	case code < 16+d.ndirect:
		base = code - 15
	default:
		x := code - d.ndirect - 16
		extra = 1 + x>>(d.npostfix+1)
		high := (2+(x>>d.npostfix)&1)<<extra - 4
		base = high<<d.npostfix + x&(1<<d.npostfix-1) + d.ndirect + 1
	}
	if code == 0 {
		flags |= distKeep
	}
	return uint64(n+extra) | uint64(n)<<8 | uint64(extra)<<16 | flags | uint64(uint32(base))<<32
}

type wideRoot = [1 << brotlibits.RootBits]uint64

// wideSecond is the entry of a code longer than RootBits, e being the root
// entry and off the start of its table.
func wideSecond(wide []uint64, off int, e, val uint64) uint64 {
	return wide[off+int(e>>32)+int(val>>brotlibits.RootBits)&(1<<((uint(e>>8)-brotlibits.RootBits)&15)-1)]
}
